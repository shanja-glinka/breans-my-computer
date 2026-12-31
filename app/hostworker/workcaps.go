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

// probeMCP stands beside the folder modes in a list of probes: the listing of the MCP tools of the host's own servers.
const probeMCP = "mcp"

// workProbes are all the probes that earn the Work capabilities of an executor.
func workProbes() []string { return append(workModes(), probeMCP) }

// probeBase is what the probe of an executor starts from. Its result is kept only while all of it still holds: a withdrawal since means
// that the binary it tried may be gone, and another announced login has a binary of its own.
type probeBase struct {
	generation uint64
	login      string
}

func (w *Worker) probeBaseOf(executor string) probeBase {
	w.mu.Lock()
	defer w.mu.Unlock()
	return probeBase{generation: w.withdrawGen[executor], login: w.announcedLogin[executor]}
}

// workProbe runs the conformance probes of the folder profile for one executor and lists the MCP tools of the host's own
// servers, and returns the capabilities earned. It never announces on a doubt: no WorkHost, an adapter without
// WorkspaceExecutor, a failed or incomplete probe, a read-mode failure for workspace.read, a write-mode failure for
// workspace.write each leave the capability out. The MCP capabilities are announced only for an executor that can run Work.
func (w *Worker) workProbe(ctx context.Context, name string, exec ports.CLIExecutor, caps ports.Capabilities) []string {
	return w.workProbeAt(ctx, name, exec, caps, w.probeBaseOf(name), workProbes())
}

// workProbeAt is workProbe for the given probes and for one that began at base. A result that is not kept is not announced either, and the
// executor earns the capabilities again only from a probe that starts later.
func (w *Worker) workProbeAt(ctx context.Context, name string, exec ports.CLIExecutor, caps ports.Capabilities, base probeBase, probes []string) []string {
	host := w.cfg.Work
	runner, ok := exec.(WorkspaceExecutor)
	if host == nil || !ok || caps.Blocked != "" {
		w.withholdWork(name)
		return nil
	}
	held := w.workCapsOf(name)
	if !held.earnedOn(caps) {
		held = workCapState{}
	}
	proof := w.proveFolders(ctx, name, runner, probes, held)
	earned, owed := proof.caps, proof.owed
	// Only sandboxed CLI profiles can start host-defined stdio servers.
	if !wire.APIExecutor(name) {
		tools, listed := w.mcpCapabilities(ctx, name, held, slices.Contains(probes, probeMCP))
		if earned = append(earned, tools...); !listed {
			owed = append(owed, probeMCP)
		}
	}
	if w.probePublishHook != nil {
		w.probePublishHook(name)
	}
	w.mu.Lock()
	now, announced := w.caps[name]
	replaced := announced && !sameBinary(now, caps) || w.announcedLogin[name] != base.login
	if replaced && !w.workCaps[name].earnedOn(now) {
		w.owesWorkProbes(name, workProbes())
	}
	if replaced || w.withdrawGen[name] != base.generation {
		w.mu.Unlock()
		w.log.WarnContext(ctx, "work probe result dropped: the executor's admission was withdrawn while it ran", slog.String("executor", name))
		return nil
	}
	if w.workCaps == nil {
		w.workCaps = map[string]workCapState{}
	}
	w.workCaps[name] = workCapState{digest: caps.BinaryDigest, version: caps.CLIVersion, probeDigest: proof.probeDigest, caps: earned}
	w.owesWorkProbes(name, owed)
	w.mu.Unlock()
	w.log.InfoContext(ctx, "work capabilities", slog.String("executor", name), slog.String("version", caps.CLIVersion), slog.Any("capabilities", earned))
	return earned
}

// sameBinary compares two looks at a CLI. The digest alone is not enough: a launcher stays the same file when the program behind it is
// replaced.
func sameBinary(a, b ports.Capabilities) bool {
	return a.BinaryDigest == b.BinaryDigest && a.CLIVersion == b.CLIVersion
}

// earnedOn reports whether the capabilities were earned on this very binary and version.
func (st workCapState) earnedOn(caps ports.Capabilities) bool {
	return st.digest == caps.BinaryDigest && st.version == caps.CLIVersion
}

// folderProof is what the folder probes of one executor came to: the capabilities, the binary that was tried where the adapter names it,
// and the modes whose probe broke off and is owed again.
type folderProof struct {
	caps        []string
	probeDigest string
	owed        []string
}

// proveFolders probes the folder modes among probes. A mode that is not asked keeps what held proved for this same binary, and so does one whose probe
// broke off: that says nothing against the binary.
func (w *Worker) proveFolders(ctx context.Context, name string, runner WorkspaceExecutor, probes []string, held workCapState) folderProof {
	var proof folderProof
	probeBinary, identifiesProbe := runner.(workspaceProbeIdentity)
	keep := func(mode string) {
		for _, capability := range orch.CanaryCapabilities(mode, true) {
			if slices.Contains(held.caps, capability) && (proof.probeDigest == "" || proof.probeDigest == held.probeDigest) {
				proof.caps, proof.probeDigest = append(proof.caps, capability), held.probeDigest
			}
		}
	}
	for _, mode := range workModes() {
		if !slices.Contains(probes, mode) {
			keep(mode)
			continue
		}
		report, err := w.probeFolder(ctx, runner, mode)
		switch {
		case err != nil:
			w.log.WarnContext(ctx, "work folder probe failed", slog.String("executor", name), slog.String("mode", mode), slog.String("reason", workProbeFailure(err)))
			proof.owed = append(proof.owed, mode)
			keep(mode)
		case !report.Passed():
			w.log.WarnContext(ctx, "work folder probe refused the profile", slog.String("executor", name), slog.String("mode", mode), slog.Int("failed_canaries", len(report.Failures())), slog.String("failed", canaryNames(report)))
		default:
			if report.BinaryDigest != "" || proof.probeDigest != "" {
				if !identifiesProbe || !matchesProbeDigest(probeBinary, report.BinaryDigest) || (proof.probeDigest != "" && proof.probeDigest != report.BinaryDigest) {
					// The CLI replaced itself between two probes: nothing is proved for the file it is now.
					w.log.WarnContext(ctx, "work folder probe failed", slog.String("executor", name), slog.String("mode", mode), slog.String("reason", "binary_changed"))
					return folderProof{owed: workModes()}
				}
				proof.probeDigest = report.BinaryDigest
			}
			proof.caps = append(proof.caps, orch.CanaryCapabilities(mode, true)...)
		}
	}
	return proof
}

// errProbeScratch means the directory of a probe could not be made.
var errProbeScratch = errors.New("the directory of the probe is not made")

// probeFolder runs the canaries of one mode in a scratch directory of its own under the host's state.
func (w *Worker) probeFolder(ctx context.Context, runner WorkspaceExecutor, mode string) (orch.CanaryReport, error) {
	root, err := os.MkdirTemp(w.cfg.Work.ProbeRoot, "probe-")
	if err != nil {
		return orch.CanaryReport{}, errors.Join(errProbeScratch, err)
	}
	defer func() { _ = os.RemoveAll(root) }()
	return runner.ProbeWorkspace(ctx, root, mode, w.cfg.Work.ReadRoots)
}

// canaryNames are the names of the canaries that failed: constants of this program, never a text of the CLI.
func canaryNames(report orch.CanaryReport) string {
	var names []string
	for _, r := range report.Results {
		if !r.Pass() {
			names = append(names, r.Name)
		}
	}
	return strings.Join(names, ",")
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
	switch {
	case errors.Is(err, errProbeScratch):
		return "probe_scratch_unavailable"
	case errors.Is(err, context.DeadlineExceeded):
		return "timeout"
	}
	return "probe_failed"
}

// mcpCapabilities lists the real tools of every MCP server of the host's own definition file and returns mcp:<server>:<tool>
// for each tool that is both on the server and in the catalogue of tools a role may be granted (D-113 item 4). A tool of the server outside
// the catalogue, remediation.execute included, is never announced. A server that does not answer keeps the tools this same binary was
// announced with, and listed is false: the listing is owed. Without ask no server is started and everything held stays.
func (w *Worker) mcpCapabilities(ctx context.Context, executor string, held workCapState, ask bool) (out []string, listed bool) {
	host := w.cfg.Work
	listed = true
	if host == nil || host.ListTools == nil {
		return nil, listed
	}
	for _, server := range host.MCP {
		var tools []string
		var err error
		if ask {
			tools, err = host.ListTools(ctx, server)
		}
		if err != nil {
			w.log.WarnContext(ctx, "mcp server not listed", slog.String("executor", executor), slog.String("server", server.Name), slog.Any("error", err))
			listed = false
		}
		if !ask || err != nil {
			for _, capability := range held.caps {
				if strings.HasPrefix(capability, orch.MCPCapability(server.Name, "")) {
					out = append(out, capability)
				}
			}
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
	return out, listed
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
// caller then calls reannounce, so the Orchestrator stops choosing this host for Work. A new probe of the new binary earns them again:
// that of a full registration, or on a personal computer the one [Worker.RetryProbes] makes.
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
	w.owesWorkProbes(executor, workProbes())
}

// withholdWork is withdrawWork for an executor that cannot run Work here at all: there is nothing to earn again.
func (w *Worker) withholdWork(executor string) {
	w.withdrawWork(executor)
	w.mu.Lock()
	defer w.mu.Unlock()
	w.owesWorkProbes(executor, nil)
}

// workTurn decides whether the envelope is a Work grant and, if it is, builds the folder profile of the turn. It returns a nil
// profile and no code for a run without a grant; a code means the turn must not start (no_send). Every condition of the
// grant is checked again here, at the start of every turn, whatever Core and the Orchestrator checked: the origin, the
// requester, the machine, the executor's current capabilities, the folder (resolved, owned, outside the protected places),
// and the protected paths inside it.
//
// exec is the CLI that runs the turn, the one of its login: another login of the same provider can have a binary of its own.
func (w *Worker) workTurn(ctx context.Context, env ports.Envelope, turn *ports.Turn, exec ports.CLIExecutor, current ports.Capabilities, project bool) (*orch.WorkspaceProfile, *folderPin, string) {
	a := env.Authority
	if project && (a == nil || !a.HasWorkGrant() || (a.WorkspaceMode != workbridgev1.WorkspaceRead && a.WorkspaceMode != workbridgev1.WorkspaceWrite) || env.Payload.WorkAttempt == nil) {
		return nil, nil, codeWorkspaceUnavailable
	}
	if a == nil || !a.HasWorkGrant() || a.WorkspaceMode == "" {
		return nil, nil, ""
	}
	host := w.cfg.Work
	_, runnable := exec.(WorkspaceExecutor)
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
	if !st.earnedOn(current) {
		w.withdrawWork(env.Executor)
		return nil, nil, codeCapabilityMissing
	}
	if st.probeDigest != "" {
		probe, ok := exec.(workspaceProbeIdentity)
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

// StandIns are the empty files and directories a Linux sandbox puts into a work folder in the place of protected paths that do not exist.
type StandIns interface {
	// Note takes down which of them are absent before a turn starts; protected are the paths the profile of the turn closes.
	Note(protected []string)
	// Sweep removes those that came since and were left, and tells how many there were.
	Sweep() int
}

// standInWatch is a folder with turns in it: how many run now, and the stand-ins of their sandboxes.
type standInWatch struct {
	StandIns
	turns int
}

// watchStandIns notes what the folder of a turn holds and returns the end of the turn: what the Linux sandbox of a CLI left there is then
// taken away. Turns that share a folder share its stand-ins, so the last of them cleans up.
func (w *Worker) watchStandIns(ctx context.Context, folder string, protected []string) func() {
	if w.cfg.StandIns == nil || folder == "" {
		return func() {}
	}
	w.standInMu.Lock()
	defer w.standInMu.Unlock()
	watch := w.standIns[folder]
	if watch == nil {
		if w.standIns == nil {
			w.standIns = map[string]*standInWatch{}
		}
		watch = &standInWatch{StandIns: w.cfg.StandIns(folder)}
		w.standIns[folder] = watch
	}
	watch.Note(protected)
	watch.turns++
	return func() {
		w.standInMu.Lock()
		defer w.standInMu.Unlock()
		watch.turns--
		if watch.turns > 0 {
			return
		}
		delete(w.standIns, folder)
		if removed := watch.Sweep(); removed > 0 {
			w.log.InfoContext(ctx, "the stand-ins of the sandbox were taken out of a work folder", slog.Int("removed", removed))
		}
	}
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
	defer w.watchStandIns(ctx, ws.Folder, ws.ReadOnly)()
	return runner.RunWorkspace(ctx, turn, ws, events)
}
