package main

import (
	"slices"

	"github.com/shanja-glinka/agent-threads/services/main/internal/adapters/serviceauth"
	"github.com/shanja-glinka/agent-threads/services/main/internal/platform/config"
	"github.com/shanja-glinka/agent-threads/services/main/internal/platform/machinehttp"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/personalv1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/hostclient"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/personalkey"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/hostworker"
)

// hostTransport is the actual startup authority choice, shared by pulls and artifact reads.
// Missing private state fails closed; startup never generates or enrolls a replacement key.
//
// A shared connected worker (HOST_SHARED_KEY_ROOT, IMPL-059 B6a) signs with the shared machine key
// family and reads attachments through the Orchestrator, as a personal machine does; it never signs
// with an HMAC key and never holds Core's attachment key.
func hostTransport(cfg config.HostWorkerConfig) (machinehttp.Signer, ports.AttachmentFetcher, error) {
	var root string
	switch {
	case cfg.PersonalKeyRoot != "":
		if err := cfg.ValidatePersonal(); err != nil {
			return nil, nil, err
		}
		root = cfg.PersonalKeyRoot
	case cfg.SharedKeyRoot != "":
		if err := cfg.ValidateShared(); err != nil {
			return nil, nil, err
		}
		root = cfg.SharedKeyRoot
	default:
		signer, err := serviceauth.NewMachineSigner([]byte(cfg.OrchKey), serviceauth.HostIssuer(cfg.HostID), serviceauth.AudienceOrchestrator)
		return signer, hostclient.NewFetcher(cfg.AttachmentFetchKey, cfg.MachineHTTPTimeout), err
	}
	var signer interface {
		machinehttp.Signer
		hostclient.PersonalRequestSigner
	}
	if cfg.SharedKeyRoot != "" {
		keys, err := cfg.VaultKeys()
		if err != nil {
			return nil, nil, err
		}
		store, err := personalkey.New(root, cfg.VaultKeyID, keys)
		if err != nil {
			return nil, nil, err
		}
		identity, key, err := store.Load(cfg.HostID)
		if err != nil {
			return nil, nil, err
		}
		signer, err = serviceauth.NewSharedSigner(key, identity.HostID, identity.Generation)
		if err != nil {
			return nil, nil, err
		}
	} else {
		personal, err := personalkey.Signer(root, cfg.HostID, cfg.VaultKeyID, cfg.VaultKeys)
		if err != nil {
			return nil, nil, err
		}
		process, err := hostclient.NewProcessSigner(personal)
		if err != nil {
			return nil, nil, err
		}
		signer = process
	}
	return signer, hostclient.NewPersonalFetcher(cfg.OrchURL, max(cfg.MachineHTTPTimeout, hostworker.LoopAudioTimeout), signer), nil
}

// selectSharedRuntime restricts a shared connected worker to the providers it installs
// (HOST_SHARED_PROVIDERS; empty keeps both) before any probe or login folder opens, so a worker
// never offers an executor, principal or login for a provider it does not run.
func selectSharedRuntime(cfg config.HostWorkerConfig, executors map[string]ports.CLIExecutor, principals []ports.PrincipalInfo, homes map[string]hostworker.PrincipalHome, loginFiles map[string][]string) (selectedExecutors map[string]ports.CLIExecutor, selectedPrincipals []ports.PrincipalInfo, selectedHomes map[string]hostworker.PrincipalHome, selectedFiles map[string][]string) {
	if !cfg.SharedConnected() || len(cfg.SharedProviders) == 0 {
		return executors, principals, homes, loginFiles
	}
	allowed := func(executor string) bool { return slices.Contains(cfg.SharedProviders, executor) }
	selectedExecutors = map[string]ports.CLIExecutor{}
	for name, executor := range executors {
		if allowed(name) {
			selectedExecutors[name] = executor
		}
	}
	selectedHomes, selectedFiles = map[string]hostworker.PrincipalHome{}, map[string][]string{}
	for _, p := range principals {
		kept := make([]string, 0, len(p.Executors))
		for _, e := range p.Executors {
			if allowed(e) {
				kept = append(kept, e)
			}
		}
		if len(kept) == 0 {
			continue
		}
		p.Executors = kept
		selectedPrincipals = append(selectedPrincipals, p)
		if home, ok := homes[p.ID]; ok {
			selectedHomes[p.ID] = home
		}
		if files, ok := loginFiles[p.ID]; ok {
			selectedFiles[p.ID] = files
		}
	}
	return selectedExecutors, selectedPrincipals, selectedHomes, selectedFiles
}

// fakePrincipalID is the principal the fake CLI of this host logs in as. A personal fake host announces the principal its
// owner enrolled it with (the host and the first executor of the enrollment): the Orchestrator refuses an inventory outside
// the approved scope, and an enrollment can name only a real executor, so the principal "<host>-fake" would never register.
// A personal fake host of an executor set announces one such principal per executor (see selectPersonalRuntime). Any other
// fake host keeps "<host>-fake".
func fakePrincipalID(cfg config.HostWorkerConfig) string {
	if cfg.PersonalKeyRoot != "" {
		return personalv1.PrincipalID(cfg.HostID, firstPersonalExecutor(cfg))
	}
	return personalv1.PrincipalID(cfg.HostID, "fake")
}

// fakeProvider is the provider the fake principal announces: the first executor of the enrollment on a personal fake host,
// since the route of an owner's computer binds a run to a principal of the executor's own provider, and "fake" otherwise.
func fakeProvider(cfg config.HostWorkerConfig) string {
	if cfg.PersonalKeyRoot != "" {
		return firstPersonalExecutor(cfg)
	}
	return "fake"
}

// firstPersonalExecutor is the first executor HOST_PERSONAL_EXECUTOR selects, the scope's Executor; empty when the value
// is invalid, which ValidatePersonal refuses before startup.
func firstPersonalExecutor(cfg config.HostWorkerConfig) string {
	if set := cfg.PersonalExecutors(); len(set) > 0 {
		return set[0]
	}
	return ""
}

// selectPersonalRuntime restricts all four real consumers before probing or opening the login folders.
// The unchanged shared path still advertises both deployment-managed provider runtimes.
//
// A personal computer keeps the executors HOST_PERSONAL_EXECUTOR selects, one or a set (IMPL-067 B7b), and for each the
// one principal "<host>-<executor>" serving that executor alone, so a run of one provider is never offered another
// provider's login and each run starts the CLI of its own executor. A personal fake host gets one fake principal per
// executor, built from the template principal and home it was given.
func selectPersonalRuntime(cfg config.HostWorkerConfig, executors map[string]ports.CLIExecutor, principals []ports.PrincipalInfo, homes map[string]hostworker.PrincipalHome) (selectedExecutors map[string]ports.CLIExecutor, selectedPrincipals []ports.PrincipalInfo, selectedHomes map[string]hostworker.PrincipalHome, loginFiles map[string][]string) {
	definitions := map[string][]string{
		cfg.HostID + "-codex": {"auth.json"}, cfg.HostID + "-claude": {".credentials.json", ".claude.json"},
	}
	if cfg.PersonalKeyRoot == "" {
		return executors, principals, homes, definitions
	}
	set := cfg.PersonalExecutors()
	selectedExecutors = map[string]ports.CLIExecutor{}
	selectedPrincipals = make([]ports.PrincipalInfo, 0, len(set))
	selectedHomes = map[string]hostworker.PrincipalHome{}
	loginFiles = map[string][]string{}
	template := fakePrincipalID(cfg)
	for _, executor := range set {
		if e, ok := executors[executor]; ok {
			selectedExecutors[executor] = e
		}
		id := personalv1.PrincipalID(cfg.HostID, executor)
		source := id
		if cfg.Fake {
			source = template
		}
		for _, p := range principals {
			if p.ID != source {
				continue
			}
			p.ID, p.Executors = id, []string{executor}
			if cfg.Fake {
				p.Provider = executor
			}
			selectedPrincipals = append(selectedPrincipals, p)
		}
		if home, ok := homes[source]; ok {
			selectedHomes[id] = home
		}
		if definition, ok := definitions[id]; ok {
			loginFiles[id] = definition
		}
	}
	return selectedExecutors, selectedPrincipals, selectedHomes, loginFiles
}
