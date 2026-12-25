package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"slices"
	"strings"

	"github.com/shanja-glinka/agent-threads/services/main/internal/platform/config"

	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/personalv1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/modelapi"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/hostworker"
)

// addAPIExecutors keeps the provider credential in its SDK. Only an explicit
// own-key permit may use a platform adapter without a configured key.
// A missing or unreadable local key leaves the provider at LoginMissing.
func addAPIExecutors(cfg config.HostWorkerConfig, executors map[string]ports.CLIExecutor, readPersonal func(string, string) (string, error)) []ports.PrincipalInfo {
	var principals []ports.PrincipalInfo
	personal := cfg.PersonalKeyRoot != ""
	for _, provider := range []string{wire.KeyProviderGemini, wire.KeyProviderDeepSeek} {
		key := cfg.GeminiAPIKey
		if provider == wire.KeyProviderDeepSeek {
			key = cfg.DeepSeekAPIKey
		}
		if personal {
			if !slices.Contains(cfg.PersonalExecutors(), provider) {
				continue
			}
			local, err := readPersonal(cfg.PersonalKeyRoot, provider)
			if err != nil {
				local = ""
			}
			key = local
		}
		key = strings.TrimSpace(key)
		id := personalv1.PrincipalID(cfg.HostID, provider)
		executors[provider] = modelapi.New(modelapi.Config{Provider: provider, Principal: id, APIKey: key})
		if personal && key == "" {
			continue
		}
		version := wire.RelayOnlyVersion
		if key != "" {
			digest := sha256.Sum256([]byte("breans/host-key/v1\x00" + id + "\x00" + key))
			version = "api-v1-" + hex.EncodeToString(digest[:16])
		}
		principals = append(principals, ports.PrincipalInfo{ID: id, Provider: provider, AuthMode: "api_key", Executors: []string{provider}, CredentialVersion: version})
	}
	return principals
}

// addAPIBackends preserves the CLI launch and write-fence policies. The SDK
// server runs in process without a CLI home or a local command interpreter.
func addAPIBackends(cfg *hostworker.AssistantLoopsConfig, probes map[string]ports.CLIExecutor) {
	if cfg.Backends == nil {
		cfg.Backends = map[string]hostworker.AssistantBackend{}
	}
	prior := cfg.WriteFence
	for name, probe := range probes {
		launcher, ok := probe.(ports.AgentServerLauncher)
		if !wire.APIExecutor(name) || !ok {
			continue
		}
		server := func(_ context.Context, principal string) (ports.AgentServerSpec, func() error, error) {
			if principal == "" || !strings.HasSuffix(principal, "-"+name) {
				return ports.AgentServerSpec{}, nil, errors.New("invalid model API principal")
			}
			return ports.AgentServerSpec{Principal: principal, RequireTurnAcknowledgment: true}, func() error { return nil }, nil
		}
		cfg.Backends[name] = hostworker.AssistantBackend{Launcher: launcher, Server: server, SessionServer: func(ctx context.Context, principal, _ string) (ports.AgentServerSpec, func() error, error) {
			return server(ctx, principal)
		}}
	}
	backends := cfg.Backends
	cfg.WriteFence = func(name string) bool {
		if wire.APIExecutor(name) {
			return backends[name].Launcher != nil
		}
		return prior != nil && prior(name)
	}
}
