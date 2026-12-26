package hostworker

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"

	orch "github.com/shanja-glinka/agent-threads/services/main/internal/domain/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/producttools"
	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/projectdeps"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/domain/gitview"
)

// Failure codes of a Work turn that cannot start. All are final refusals before any process: the receipt is no_send.
const (
	// codeCapabilityMissing means the grant names a capability this host does not announce for the executor now.
	codeCapabilityMissing = "capability_missing"
	// codeWorkspaceUnavailable means the folder cannot be used: the work core has none, the rules refuse it, or it changed.
	codeWorkspaceUnavailable = "workspace_unavailable"
)

// workCapState is what the probes earned for one executor, bound to the binary they ran on: a changed binary or version
// withdraws every capability (IMPL-067 B4 item 12).
type workCapState struct {
	digest, version, probeDigest string
	caps                         []string
}

type workspaceProbeIdentity interface {
	WorkspaceProbeDigest() (string, error)
}

// workProbe runs the conformance probes of the folder profile for one executor and lists the MCP tools of the host's own
// servers, and returns the capabilities earned. It never announces on a doubt: no WorkHost, an adapter without
// WorkspaceExecutor, a failed or incomplete probe, a read-mode failure for workspace.read, a write-mode failure for
// workspace.write each leave the capability out. The MCP capabilities are announced only for an executor that can run Work.
func (w *Worker) workProbe(ctx context.Context, name string, exec ports.CLIExecutor, caps ports.Capabilities) []string {
	return w.workProbeAt(ctx, name, exec, caps, w.withdrawGeneration(name))
}

// workProbeAt is workProbe for a probe that began at withdrawal generation gen of the executor. If a withdrawal happened since,
// the binary this probe tried may be gone (a turn saw another one while the probe ran): its result is not kept and not announced,
// and the executor earns the capabilities again only from a probe that starts after the withdrawal.
func (w *Worker) workProbeAt(ctx context.Context, name string, exec ports.CLIExecutor, caps ports.Capabilities, gen uint64) []string {
	host := w.cfg.Work
	runner, ok := exec.(WorkspaceExecutor)
	if host == nil || !ok || caps.Blocked != "" {
		w.withdrawWork(name)
		return nil
	}
	var earned []string
	var probeDigest string
	probeBinary, identifiesProbe := runner.(workspaceProbeIdentity)
probeModes:
	for _, mode := range workModes() {
		root, err := os.MkdirTemp(host.ProbeRoot, "probe-")
		if err != nil {
			w.log.WarnContext(ctx, "work folder probe not run", slog.String("executor", name), slog.String("mode", mode), slog.String("reason", "probe_scratch_unavailable"))
			continue
		}
		report, err := runner.ProbeWorkspace(ctx, root, mode, host.ReadRoots)
		_ = os.RemoveAll(root) // the probe's own scratch directory under the host's state
		switch {
		case err != nil:
			w.log.WarnContext(ctx, "work folder probe failed", slog.String("executor", name), slog.String("mode", mode), slog.String("reason", workProbeFailure(err)))
		case !report.Passed():
			w.log.WarnContext(ctx, "work folder probe refused the profile", slog.String("executor", name), slog.String("mode", mode), slog.Int("failed_canaries", len(report.Failures())))
		default:
			if report.BinaryDigest != "" || probeDigest != "" {
				if !identifiesProbe || !matchesProbeDigest(probeBinary, report.BinaryDigest) || (probeDigest != "" && probeDigest != report.BinaryDigest) {
					w.log.WarnContext(ctx, "work folder probe failed", slog.String("executor", name), slog.String("mode", mode), slog.String("reason", "binary_changed"))
					earned, probeDigest = nil, ""
					break probeModes
				}
				probeDigest = report.BinaryDigest
			}
			earned = append(earned, orch.CanaryCapabilities(mode, true)...)
		}
	}
	// Only sandboxed CLI profiles can start host-defined stdio servers.
	if !wire.APIExecutor(name) {
		earned = append(earned, w.mcpCapabilities(ctx, name)...)
	}
	if w.probePublishHook != nil {
		w.probePublishHook(name)
	}
	w.mu.Lock()
	if w.withdrawGen[name] != gen {
		w.mu.Unlock()
		w.log.WarnContext(ctx, "work probe result dropped: the executor's admission was withdrawn while it ran", slog.String("executor", name))
		return nil
	}
	if w.workCaps == nil {
		w.workCaps = map[string]workCapState{}
	}
	w.workCaps[name] = workCapState{digest: caps.BinaryDigest, version: caps.CLIVersion, probeDigest: probeDigest, caps: earned}
	w.mu.Unlock()
	w.log.InfoContext(ctx, "work capabilities", slog.String("executor", name), slog.String("version", caps.CLIVersion), slog.Any("capabilities", earned))
	return earned
}

func matchesProbeDigest(probe workspaceProbeIdentity, expected string) bool {
	current, err := probe.WorkspaceProbeDigest()
	return err == nil && expected != "" && current == expected
}

// workProbeFailure maps a probe failure to a closed diagnostic code.
func workProbeFailure(err error) string {
	var tailed interface{ StderrTail() string }
	if errors.As(err, &tailed) {
		tail := strings.ToLower(tailed.StderrTail())
		switch {
		case strings.Contains(tail, "setup token is missing"), strings.Contains(tail, "not logged in"):
			return "auth_required"
		case strings.Contains(tail, "unsupported version"):
			return "version_mismatch"
		case strings.Contains(tail, "permission denied"):
			return "workspace_denied"
		}
	}
	var exited interface{ ExitStatus() int }
	if errors.As(err, &exited) {
		return fmt.Sprintf("exit=%d", exited.ExitStatus())
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return "timeout"
	}
	return "probe_failed"
}

// mcpCapabilities lists the real tools of every MCP server of the host's own definition file and returns mcp:<server>:<tool>
// for each tool that is both on the server and in the catalogue of tools a role may be granted (D-113 item 4). A server that cannot
// be listed announces nothing; a tool of the server outside the catalogue, remediation.execute included, is never announced.
func (w *Worker) mcpCapabilities(ctx context.Context, executor string) []string {
	host := w.cfg.Work
	if host == nil || host.ListTools == nil {
		return nil
	}
	var out []string
	for _, server := range host.MCP {
		tools, err := host.ListTools(ctx, server)
		if err != nil {
			w.log.WarnContext(ctx, "mcp server not listed", slog.String("executor", executor), slog.String("server", server.Name), slog.Any("error", err))
			continue
		}
		// The CLIs write a tool name with every unusual character as "_" (Claude Code's permission rule is matched against that
		// spelling), so two tools of one server that share it cannot be told apart: neither is granted.
		spelled := map[string]int{}
		for _, tool := range sortedUnique(tools) {
			spelled[orch.MCPNameSegment(tool)]++
		}
		for _, tool := range sortedUnique(tools) {
			if spelled[orch.MCPNameSegment(tool)] > 1 {
				w.log.WarnContext(ctx, "mcp tool name is ambiguous in the CLI's spelling; not announced", slog.String("server", server.Name), slog.String("tool", tool))
				continue
			}
			if orch.MCPAllowed(server.Name, tool) {
				out = append(out, orch.MCPCapability(server.Name, tool))
			}
		}
	}
	return out
}

// workCapsOf returns a copy of the capabilities earned for the executor and the binary they were earned on.
func (w *Worker) workCapsOf(executor string) workCapState {
	w.mu.Lock()
	defer w.mu.Unlock()
	st := w.workCaps[executor]
	st.caps = slices.Clone(st.caps)
	return st
}

// withdrawWork forgets what the executor's probe earned: a changed or blocked binary or version proves nothing any more. The
// caller then calls reannounce, so the Orchestrator stops choosing this host for Work; a later Probe, and so a later full
// registration, announces the Work capabilities again only after a new probe passed.
func (w *Worker) withdrawWork(executor string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.withdrawGen == nil {
		w.withdrawGen = map[string]uint64{}
	}
	w.withdrawGen[executor]++
	if st, ok := w.workCaps[executor]; ok && len(st.caps) > 0 {
		w.log.Warn("work capabilities withdrawn: the executor's binary or version changed", slog.String("executor", executor))
		// The Orchestrator still lists them until a registration without them reaches it (see reannounce).
	}
	delete(w.workCaps, executor)
}

// workTurn decides whether the envelope is a Work grant and, if it is, builds the folder profile of the turn. It returns a nil
// profile and no code for a run without a grant; a code means the turn must not start (no_send). Every condition of the
// grant is checked again here, at the start of every turn, whatever Core and the Orchestrator checked: the origin, the
// requester, the machine, the executor's current capabilities, the folder (resolved, owned, outside the protected places),
// and the protected paths inside it.
func (w *Worker) workTurn(ctx context.Context, env ports.Envelope, turn *ports.Turn, current ports.Capabilities, project bool) (*orch.WorkspaceProfile, *folderPin, string) {
	a := env.Authority
	if project && (a == nil || !a.HasWorkGrant() || (a.WorkspaceMode != workbridgev1.WorkspaceRead && a.WorkspaceMode != workbridgev1.WorkspaceWrite) || env.Payload.WorkAttempt == nil) {
		return nil, nil, codeWorkspaceUnavailable
	}
	if a == nil || !a.HasWorkGrant() || a.WorkspaceMode == "" {
		return nil, nil, ""
	}
	host := w.cfg.Work
	runnable := false
	if _, ok := w.cfg.Executors[env.Executor].(WorkspaceExecutor); ok {
		runnable = true
	}
	switch {
	case host == nil || !runnable:
		return nil, nil, codeCapabilityMissing
	case a.Origin != orch.OriginCoreWork.Scope() || a.PersonalHostID == "" || a.PersonalHostID != w.cfg.HostID:
		return nil, nil, codeWorkspaceUnavailable
	case a.CrossPerson() || orch.CrossPersonRun(a, env.SelectedRoute) || a.RequesterID == "" || (host.OwnerID != "" && a.RequesterID != host.OwnerID):
		// Another person's run never gets the folder or MCP (D-113 item 2).
		return nil, nil, codeWorkspaceUnavailable
	case env.Tools == producttools.Catalog:
		return nil, nil, codeWorkspaceUnavailable
	}
	// The capabilities are re-verified against what this host announces now, for the binary it runs now.
	st := w.workCapsOf(env.Executor)
	if st.digest != current.BinaryDigest || st.version != current.CLIVersion {
		w.withdrawWork(env.Executor)
		return nil, nil, codeCapabilityMissing
	}
	if st.probeDigest != "" {
		probe, ok := w.cfg.Executors[env.Executor].(workspaceProbeIdentity)
		if !ok || !matchesProbeDigest(probe, st.probeDigest) {
			w.withdrawWork(env.Executor)
			return nil, nil, codeCapabilityMissing
		}
		turn.WorkspaceProbeDigest = st.probeDigest
		turn.WorkspaceLauncherDigest = st.digest
	}
	if a.WithinWorkGrant(st.caps) != nil {
		return nil, nil, codeCapabilityMissing
	}
	mcp, ok := w.grantedMCP(a.GrantedCapabilities)
	if !ok {
		return nil, nil, codeCapabilityMissing
	}
	if a.WorkspaceMode == workbridgev1.WorkspaceNone {
		if len(mcp) == 0 && env.Payload.WorkAttempt == nil {
			return nil, nil, "" // nothing is granted: the ordinary deny profile applies
		}
		ws := &orch.WorkspaceProfile{Mode: workbridgev1.WorkspaceNone, MCP: mcp, NativeWorkSkills: env.Payload.WorkAttempt != nil}
		if env.Payload.WorkAttempt != nil && turn.Home != "" {
			// A turn without a folder still has the area of its turn (D-179 item 6): the files a person attached are copied into it,
			// the tools of the role read them there and create new files there, and the files the agent attaches to its result are
			// read from it. It is private (0700) and lies beside the home of the turn, where the session of a turn with a folder lies;
			// the CLI is given no access to it (the profile of mode none opens nothing of the disk), only the tools of the role are.
			// A session that cannot be made leaves the turn as before, without an area.
			session := filepath.Join(filepath.Dir(turn.Home), "tools")
			if err := os.MkdirAll(session, 0o700); err == nil {
				ws.Session = session
			} else {
				w.log.WarnContext(ctx, "the area of a turn without a folder is not made", slog.String("attempt", env.AttemptID), slog.Any("error", err))
			}
		}
		return ws, nil, ""
	}
	cooperatorRead := a.AgentID == "system:cooperator" && a.WorkspaceMode == workbridgev1.WorkspaceRead
	if cooperatorRead && (env.Payload.WorkAttempt == nil || !env.Payload.WorkAttempt.Personal) {
		return nil, nil, codeWorkspaceUnavailable
	}
	if host.Source == nil {
		return nil, nil, codeWorkspaceUnavailable
	}
	var ref WorkspaceRef
	var err error
	if project && !cooperatorRead {
		source, ok := host.Source.(projectWorkspaceSource)
		if !ok {
			return nil, nil, codeWorkspaceUnavailable
		}
		ref, err = source.ProjectWorkspace(ctx, a.ContainerID, workParticipantBinding(env), a.WorkspaceMode)
		if err != nil {
			w.log.WarnContext(ctx, "project workspace unavailable", slog.String("attempt", env.AttemptID), slog.Any("error", err))
		}
	} else {
		ref, err = host.Source.Workspace(ctx, a.ContainerID)
	}
	if err != nil || ref.RealPath == "" {
		return nil, nil, codeWorkspaceUnavailable
	}
	// The work core may register a wider mode than this run is granted; it may never be narrower.
	if ref.Mode != a.WorkspaceMode && (a.WorkspaceMode != workbridgev1.WorkspaceRead || ref.Mode != workbridgev1.WorkspaceWrite) {
		return nil, nil, codeWorkspaceUnavailable
	}
	resolved, err := host.Rules.Check(ref.RealPath)
	if err != nil {
		w.log.WarnContext(ctx, "work folder refused", slog.String("attempt", env.AttemptID), slog.Any("error", err))
		return nil, nil, codeWorkspaceUnavailable
	}
	pin, err := pinFolder(resolved)
	if err != nil {
		return nil, nil, codeWorkspaceUnavailable
	}
	if a.WorkspaceMode == workbridgev1.WorkspaceWrite {
		// The files the platform keeps in the folder stay out of the commits of the project (IMPL-072, live check of 17 November): the
		// local exclude file of the clone, never the .gitignore of the owner. A failure only leaves git as it was; the turn goes on.
		if err := excludeServiceFiles(resolved); err != nil {
			w.log.WarnContext(ctx, "the service files of the folder are not excluded from git", slog.String("attempt", env.AttemptID), slog.Any("error", err))
		}
	}
	protected, err := orch.ProtectedInside(resolved, a.WorkspaceMode == workbridgev1.WorkspaceWrite)
	if err != nil {
		pin.Close()
		return nil, nil, codeWorkspaceUnavailable
	}
	session := filepath.Join(filepath.Dir(turn.Home), "tools")
	ws := &orch.WorkspaceProfile{
		Mode: a.WorkspaceMode, Folder: resolved, Session: session, ReadRoots: existing(host.ReadRoots),
		DenyPaths: existing(append(slices.Clone(host.DenyPaths), orch.SystemTmp())),
		ReadOnly:  protected, DenyGlobs: orch.WorkspaceDenyGlobs(), NoWriteGlobs: orch.WorkspaceNoWriteGlobs(), MCP: mcp,
		// The adapter calls it right before the CLI starts and while it runs (item 10, N5).
		Verify: pin.Verify,
	}
	if cooperatorRead {
		for _, glob := range orch.WorkspaceSecretGlobs() {
			ws.DenyGlobs = append(ws.DenyGlobs, glob, "**/"+glob)
		}
	}
	if ws.Validate() != nil {
		pin.Close()
		return nil, nil, codeWorkspaceUnavailable
	}
	// A box is a git worktree: git of its shell needs the repository, which lies outside the folder. The computer gives the
	// tools a view of it to read (package gitview); when the view cannot be made, or does not fit the profile, the turn runs as
	// before and the roles read git through their tools. The turn never fails because of the view (IMPL-071, N17).
	if view, closed := gitview.Build(resolved, filepath.Join(filepath.Dir(turn.Home), "gitview")); closed == "" {
		ws.GitReads, ws.GitEnv = view.Reads, view.Env
		if ws.Validate() != nil {
			ws.GitReads, ws.GitEnv = nil, nil
			w.log.WarnContext(ctx, "the repository of the box stays closed", slog.String("attempt", env.AttemptID), slog.String("reason", "profile"))
		}
	} else if closed != gitview.NotWorktree {
		w.log.WarnContext(ctx, "the repository of the box stays closed", slog.String("attempt", env.AttemptID), slog.String("reason", closed))
	}
	for _, dir := range ws.SessionDirs() {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			pin.Close()
			return nil, nil, codeWorkspaceUnavailable
		}
	}
	turn.UserPrompt = appendUnprepared(turn.UserPrompt, ref.Unprepared)
	return ws, pin, ""
}

// appendUnprepared tells the participant why the dependencies of the project are not in its folder (D-223 item 1), so a check that
// cannot run is not taken for a defect of the change. A cause this program does not know is named as a failed installation.
func appendUnprepared(prompt, cause string) string {
	switch cause {
	case "":
		return prompt
	case projectdeps.CauseNoGuard, projectdeps.CauseNoBubblewrap:
		why := "the system of this computer did not let us keep the code of the project away from the files of the owner"
		if cause == projectdeps.CauseNoBubblewrap {
			why = "the computer of the owner has no bubblewrap, which keeps the code of the project away from the files of the owner"
		}
		return prompt + "\n\n## Running the project\nNothing of the project runs here, neither an installation nor a check nor a page: " + why +
			". Do not try to run it. Check by reading and name this cause in your result."
	}
	why, ok := map[string]string{
		projectdeps.CauseNoNPM: "the computer of the owner has no Node.js with npm", projectdeps.CauseNoPNPM: "the computer of the owner has no pnpm",
		projectdeps.CauseNoYarn: "the computer of the owner has no yarn", projectdeps.CauseNoGo: "the computer of the owner has no Go",
		projectdeps.CauseNoNetwork: "the package registry did not answer", projectdeps.CauseNoSpace: "the disk of the owner has no room",
		projectdeps.CauseLockMismatch: "the lock file does not match the manifest", projectdeps.CauseTimeout: "the installation did not finish in time",
		projectdeps.CauseNoUV: "the computer of the owner has no uv", projectdeps.CauseNoPython: "the computer of the owner has no Python",
		projectdeps.CauseNoPoetry: "the computer of the owner has no Poetry", projectdeps.CauseNoPHP: "the computer of the owner has no PHP",
		projectdeps.CauseNoComposer: "the computer of the owner has no Composer", projectdeps.CauseNoBun: "the computer of the owner has no Bun",
		projectdeps.CauseNoCargo: "the computer of the owner has no Rust with cargo", projectdeps.CauseNoJava: "the computer of the owner has no Java",
		projectdeps.CauseNoGradle: "the computer of the owner has no Gradle", projectdeps.CauseNoMaven: "the computer of the owner has no Maven",
		projectdeps.CauseNoDotnet: "the computer of the owner has no .NET SDK", projectdeps.CauseNoRuby: "the computer of the owner has no Ruby with Bundler",
	}[cause]
	if !ok {
		why = "the installation failed"
	}
	return prompt + "\n\n## Dependencies of the project\nThey are not installed in your folder: " + why +
		". A check that fails without them says nothing about the change. If you hold the tool project_prepare, try it once; otherwise name this cause in your result."
}

// existing keeps the paths that exist now: a root the sandbox is told about must be there to be matched.
func existing(paths []string) []string {
	var out []string
	for _, p := range paths {
		if p == "" {
			continue
		}
		if resolved, err := filepath.EvalSymlinks(p); err == nil && !slices.Contains(out, resolved) {
			out = append(out, resolved)
		}
	}
	return out
}

// grantedMCP builds the MCP servers a run is granted from its granted capabilities: only servers of the host's own
// definition file, only tools both listed on the server at start and in the catalogue, never an action. A granted tool the host
// does not announce makes the grant not satisfiable (ok false).
func (w *Worker) grantedMCP(granted []string) ([]orch.WorkMCP, bool) {
	host := w.cfg.Work
	byServer := map[string][]string{}
	for _, name := range granted {
		if !strings.HasPrefix(name, "mcp:") {
			continue
		}
		parts := strings.Split(name, ":")
		if len(parts) != 3 || !orch.MCPAllowed(parts[1], parts[2]) {
			return nil, false
		}
		byServer[parts[1]] = append(byServer[parts[1]], parts[2])
	}
	if len(byServer) == 0 {
		return nil, true
	}
	if host == nil {
		return nil, false
	}
	var out []orch.WorkMCP
	for _, def := range host.MCP {
		tools, ok := byServer[def.Name]
		if !ok {
			continue
		}
		def.Tools = sortedUnique(tools)
		out = append(out, def)
		delete(byServer, def.Name)
	}
	return out, len(byServer) == 0
}

// runTurn runs the turn through the folder profile when the attempt has one, otherwise through the ordinary executor. The
// pinned folder is verified once more right before the CLI starts, so a path swapped since the check is refused.
func (w *Worker) runTurn(ctx context.Context, a *attempt, exec ports.CLIExecutor, turn ports.Turn, events chan<- ports.TurnEvent) (ports.TurnResult, error) {
	if a.workspace == nil {
		return exec.Run(ctx, turn, events)
	}
	runner, ok := exec.(WorkspaceExecutor)
	if !ok {
		return ports.TurnResult{}, errors.Join(ports.ErrNotStarted, errors.New("executor has no work folder profile"))
	}
	if a.pin != nil {
		if err := a.pin.Verify(); err != nil {
			return ports.TurnResult{}, errors.Join(ports.ErrNotStarted, err)
		}
	}
	ws := *a.workspace
	if ws.Mode != workbridgev1.WorkspaceNone {
		// The protected paths are read again right before the start: a hooksPath or an included file that appeared since the
		// profile was built is protected too (N5).
		protected, err := orch.ProtectedInside(ws.Folder, ws.Writable())
		if err != nil {
			return ports.TurnResult{}, errors.Join(ports.ErrNotStarted, fmt.Errorf("work folder protected paths: %w", err))
		}
		ws.ReadOnly = protected
	}
	if err := ws.Validate(); err != nil {
		return ports.TurnResult{}, errors.Join(ports.ErrNotStarted, fmt.Errorf("work folder profile: %w", err))
	}
	return runner.RunWorkspace(ctx, turn, ws, events)
}
