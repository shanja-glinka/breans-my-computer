package hostworker

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"time"

	orch "github.com/shanja-glinka/agent-threads/services/main/internal/domain/orchestration"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	ws1 "github.com/shanja-glinka/agent-threads/services/main/internal/wire/worksessionv1"
)

// Reasons a start with a worker profile is refused with (IMPL-059 B8d2b). They are safe codes: the UI maps them to text
// (B8e), and no value of a profile or a secret ever travels with them.
const (
	// reasonWorkerProfileUnavailable: the snapshot of the profile cannot be fetched, checked, resolved or launched.
	reasonWorkerProfileUnavailable = "worker_profile_unavailable"
	// reasonExternalToolsUnavailable: the listener of the session or its external routes cannot be installed.
	reasonExternalToolsUnavailable = orch.WorkReasonExternalToolsUnavailable
)

// workerProfileTimeout bounds the snapshot fetch of one start; workerInstallTimeout bounds one route installation.
const (
	workerProfileTimeout = 20 * time.Second
	workerInstallTimeout = 10 * time.Second
)

// workerLauncher is a launcher that starts a session of a worker profile (IMPL-059 B8d2b); the adapter's Launcher implements
// it beside [ports.InteractiveLauncher]. A launcher without it refuses a profile start, so a profile never runs without its
// servers and instructions.
type workerLauncher interface {
	LaunchWorker(args ws1.StartArgs, dir, home, journal string, w orch.WorkerLaunch) (ports.InteractiveLaunch, error)
}

// workerPlan is the worker profile of one start (IMPL-059 B8d2b): the launch part of the document and the external servers
// with their resolved header values (held in memory for the listener only). The Claude MCP file of the servers is built by
// the launch, beside the product declaration, and installed by the root launcher (IMPL-059 D18).
type workerPlan struct {
	launch   orch.WorkerLaunch
	external []ports.ExternalServer
}

// workerPlanFor returns the worker profile of a start, read from the snapshot the session recorded (IMPL-059 B8c, B8d2b).
// It returns nil and no reason for a session without a profile and for a snapshot that adds nothing to the launch; those
// start as they did before profiles existed. A snapshot that cannot be fetched, checked or resolved refuses the start with
// [reasonWorkerProfileUnavailable]. The fetch uses the session's own id and the reference it recorded, so a restart or a
// continuation reads the same version again and resolves its secrets anew.
func (m *WorkSessions) workerPlanFor(ctx context.Context, args ws1.StartArgs) (plan *workerPlan, reason string) {
	if args.WorkerProfile == nil || orch.IsEmptyWorkerProfileDigest(args.WorkerProfile.Digest) {
		return nil, ""
	}
	ref := orch.WorkerProfileRef{ID: args.WorkerProfile.ID, Version: args.WorkerProfile.Version, Digest: args.WorkerProfile.Digest}
	plan, _, err := m.fetchWorkerPlan(ctx, args.SessionID, ref, args.Profile)
	if err != nil {
		m.log.WarnContext(ctx, "worker profile refused", slog.String("session", args.SessionID), slog.Any("error", err))
		return nil, reasonWorkerProfileUnavailable
	}
	return plan, ""
}

// fetchWorkerPlan fetches the snapshot of ref that session sessionID records, checks it and builds the plan of mode (nil when
// the launch adds nothing). permanent is true when the snapshot itself is refused (another reference or digest, a document or a
// secret that does not check): the same answer would come back, so a retry cannot help. A failed fetch is not permanent. The
// error never carries a value.
func (m *WorkSessions) fetchWorkerPlan(ctx context.Context, sessionID string, ref orch.WorkerProfileRef, mode string) (plan *workerPlan, permanent bool, err error) {
	if m.cfg.Profiles == nil {
		return nil, true, errors.New("the host has no profile source")
	}
	fetchCtx, cancel := context.WithTimeout(ctx, workerProfileTimeout)
	profile, err := m.cfg.Profiles.WorkSessionProfile(fetchCtx, sessionID, ref)
	cancel()
	if err != nil {
		return nil, profileRefused(err), err
	}
	plan, err = checkWorkerProfile(ref, profile, mode)
	if err != nil {
		return nil, true, err
	}
	return plan, false, nil
}

// profileRefused reports whether a failed snapshot fetch is a refusal of the snapshot itself, which another read would repeat: a
// digest that does not match, a secret the Orchestrator does not hold, or a session that may not read it. Any other failure (a
// timeout, an unreachable Orchestrator, an unavailable store) may pass and is retried.
func profileRefused(err error) bool {
	if code, ok := orch.WorkerProfileCodeOf(err); ok {
		return code == orch.WorkerProfileDigestMismatch || code == orch.WorkerProfileSecretMissing
	}
	return errors.Is(err, orch.ErrWorkSessionForbidden)
}

// checkWorkerProfile checks a fetched snapshot against the reference the session recorded and builds the plan of a session in
// mode. It re-derives the digest from the document, so a document that does not match its recorded digest never launches, and
// it resolves each server's secret headers from the values the snapshot carries. A secret the snapshot names but does not hold,
// or a value outside visible ASCII, refuses the snapshot. The errors never carry a value. It returns nil when the launch adds
// nothing.
func checkWorkerProfile(ref orch.WorkerProfileRef, profile ports.WorkSessionProfile, mode string) (*workerPlan, error) {
	if profile.Ref != ref {
		return nil, orch.ErrWorkSessionForbidden
	}
	digest, err := orch.WorkerProfileDigest(profile.Document)
	if err != nil {
		return nil, err
	}
	if digest != ref.Digest {
		return nil, orch.NewWorkerProfileError(orch.WorkerProfileDigestMismatch)
	}
	launch, err := orch.NewWorkerLaunch(profile.Document, mode)
	if err != nil {
		return nil, err
	}
	if launch.Empty() {
		return nil, nil
	}
	values := make(map[orch.SecretRef][]byte, len(profile.Secrets))
	for _, s := range profile.Secrets {
		values[s.Secret] = s.Value
	}
	plan := &workerPlan{launch: launch}
	for _, s := range launch.Servers {
		server := profile.Document.MCPServers[s.Name]
		headers := make(map[string]string, len(server.Headers))
		for header, secret := range server.Headers {
			value, ok := values[secret]
			if !ok {
				return nil, orch.NewWorkerProfileError(orch.WorkerProfileSecretMissing)
			}
			if err := orch.ValidateSecretValue(value); err != nil {
				return nil, err
			}
			headers[header] = string(value)
		}
		plan.external = append(plan.external, ports.ExternalServer{
			Name: s.Name, URL: server.URL, Headers: headers, Tools: slices.Clone(s.Tools), ReadOnly: s.ReadOnly,
		})
	}
	return plan, nil
}

// launchSession asks the launcher for the command of one start: a plain launch without a profile, and otherwise the launch
// with the profile's launch part and the MCP configuration file the plan names (IMPL-059 B8d2b).
func (m *WorkSessions) launchSession(args ws1.StartArgs, dir, home, journal string, plan *workerPlan) (ports.InteractiveLaunch, error) {
	if plan == nil {
		return m.cfg.Launcher.Launch(args, dir, home, journal)
	}
	wl, ok := m.cfg.Launcher.(workerLauncher)
	if !ok {
		return ports.InteractiveLaunch{}, errors.New("launcher cannot start a worker profile")
	}
	return wl.LaunchWorker(args, dir, home, journal, plan.launch)
}
