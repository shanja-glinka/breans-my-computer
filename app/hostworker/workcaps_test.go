package hostworker

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	orch "github.com/shanja-glinka/agent-threads/services/main/internal/domain/orchestration"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workskillv1"
)

// fakeWorkExec is a CLI adapter with a folder profile whose probe verdicts the test chooses.
type fakeWorkExec struct {
	version, digest string
	passRead        bool
	passWrite       bool
	probes          atomic.Int32
	ran             []orch.WorkspaceProfile
	plain           int
	probeErr        atomic.Pointer[error]
	// onProbe, when set, runs at the start of a folder probe; its error breaks the probe off.
	onProbe func(mode string) error
}

func (f *fakeWorkExec) Probe(context.Context) (ports.Capabilities, error) {
	return ports.Capabilities{Executor: "codex", CLIVersion: f.version, BinaryDigest: f.digest, Features: []string{"start"}}, nil
}

func (f *fakeWorkExec) Run(context.Context, ports.Turn, chan<- ports.TurnEvent) (ports.TurnResult, error) {
	f.plain++
	return ports.TurnResult{}, nil
}

func (f *fakeWorkExec) RunWorkspace(_ context.Context, _ ports.Turn, ws orch.WorkspaceProfile, _ chan<- ports.TurnEvent) (ports.TurnResult, error) {
	f.ran = append(f.ran, ws)
	return ports.TurnResult{}, nil
}

func (f *fakeWorkExec) ProbeWorkspace(_ context.Context, _, mode string, _ []string) (orch.CanaryReport, error) {
	f.probes.Add(1)
	if e := f.probeErr.Load(); e != nil {
		return orch.CanaryReport{}, *e
	}
	if f.onProbe != nil {
		if err := f.onProbe(mode); err != nil {
			return orch.CanaryReport{}, err
		}
	}
	pass := (mode == "read" && f.passRead) || (mode == "write" && f.passWrite)
	var r orch.CanaryReport
	for i := range 12 {
		got := "denied"
		if !pass && i == 0 {
			got = "allowed"
		}
		r.Results = append(r.Results, orch.CanaryResult{Name: "c", Want: "denied", Got: got})
	}
	return r, nil
}

type fakeSource struct {
	ref  WorkspaceRef
	err  error
	asks []string
}

type fakeProjectSource struct {
	*fakeSource
	ref    projectWorkspaceRequest
	answer WorkspaceRef
	err    error
}

type projectWorkspaceRequest struct {
	container, mode string
	binding         ports.WorkParticipantBinding
}

func (s *fakeProjectSource) ProjectWorkspace(_ context.Context, container string, binding ports.WorkParticipantBinding, mode string) (WorkspaceRef, error) {
	s.ref = projectWorkspaceRequest{container: container, mode: mode, binding: binding}
	return s.answer, s.err
}

func (s *fakeSource) Workspace(_ context.Context, id string) (WorkspaceRef, error) {
	s.asks = append(s.asks, id)
	return s.ref, s.err
}

type workFixture struct {
	w      *Worker
	exec   *fakeWorkExec
	source *fakeSource
	folder string
	home   string
	env    ports.Envelope
	turn   ports.Turn
}

func newWorkFixture(t *testing.T) *workFixture {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	home := filepath.Join(root, "owner")
	folder := filepath.Join(home, "projects", "app")
	state := filepath.Join(root, "state")
	for _, d := range []string{folder, state, filepath.Join(home, ".ssh"), filepath.Join(state, "sessions", "a1", "home")} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	exec := &fakeWorkExec{version: "0.166.0", digest: "d1", passRead: true, passWrite: true}
	src := &fakeSource{ref: WorkspaceRef{RealPath: folder, Mode: "write"}}
	host := &WorkHost{
		Source: src, Rules: FolderRules{Home: home, Forbidden: []string{state}, UID: os.Getuid(), SystemRoots: []string{"/etc"}},
		ReadRoots: []string{filepath.Join(root, "toolchain")}, DenyPaths: []string{filepath.Join(home, ".ssh")}, ProbeRoot: state,
	}
	w := &Worker{cfg: Config{HostID: "host-1", Executors: map[string]ports.CLIExecutor{"codex": exec}, Work: host, StateRoot: state}, log: slog.New(slog.DiscardHandler), caps: map[string]ports.Capabilities{}}
	f := &workFixture{w: w, exec: exec, source: src, folder: folder, home: home}
	f.env = ports.Envelope{AttemptID: "a1", Executor: "codex", Tools: "none", Authority: &orch.ProviderAuthority{
		Origin: orch.OriginCoreWork.Scope(), PersonalHostID: "host-1", PersonalWorkerGeneration: 1, ContainerID: "container-1",
		RequesterID: "owner", BudgetOwnerID: "owner", WorkspaceMode: "write", GrantedCapabilities: []string{"workspace.write"},
	}}
	f.turn = ports.Turn{Home: filepath.Join(state, "sessions", "a1", "home")}
	w.Probe(context.Background())
	return f
}

func (f *workFixture) current() ports.Capabilities {
	c, _ := f.exec.Probe(context.Background())
	return c
}

func (f *workFixture) run(t *testing.T) (*orch.WorkspaceProfile, *folderPin, string) {
	t.Helper()
	return f.w.workTurn(context.Background(), f.env, &f.turn, f.w.cfg.Executors[f.env.Executor], f.current(), false)
}

func TestProjectWorkspaceUsesTheExactNativeBindingAndRefusesLegacyFallback(t *testing.T) {
	f := newWorkFixture(t)
	f.env.HostGeneration, f.env.Fence = 2, 17
	f.env.Payload.WorkAttempt = &workskillv1.AttemptRef{WorkID: "work-1", ExecutionRequestID: "exec-2"}
	lane := filepath.Join(f.home, "project-box")
	if err := os.Mkdir(lane, 0o700); err != nil {
		t.Fatal(err)
	}
	source := &fakeProjectSource{fakeSource: f.source, answer: WorkspaceRef{RealPath: lane, Mode: "write"}}
	f.w.cfg.Work.Source = source
	turn := func() (*orch.WorkspaceProfile, *folderPin, string) {
		return f.w.workTurn(t.Context(), f.env, &f.turn, f.w.cfg.Executors[f.env.Executor], f.current(), true)
	}
	ws, pin, code := turn()
	if pin != nil {
		defer pin.Close()
	}
	if code != "" || ws == nil || ws.Folder != lane || ws.Mode != "write" ||
		source.ref != (projectWorkspaceRequest{container: "container-1", mode: "write", binding: workParticipantBinding(f.env)}) {
		t.Fatalf("workspace %+v, code %q, request %+v", ws, code, source.ref)
	}
	source.err = errors.New("the project box cannot be composed")
	if ws, _, code = turn(); ws != nil || code != codeWorkspaceUnavailable || len(f.source.asks) != 0 {
		t.Fatalf("the host fell through to the Work box on a project refusal: workspace %+v, %q, requests %v", ws, code, f.source.asks)
	}
	f.w.cfg.Work.Source = f.source
	if ws, _, code = turn(); ws != nil || code != codeWorkspaceUnavailable || len(f.source.asks) != 0 {
		t.Fatalf("the host fell through to the Work box without a project resolver: workspace %+v, %q, requests %v", ws, code, f.source.asks)
	}
}

func TestCooperatorReadUsesTheCommonWorkFolderOnlyForTheOwner(t *testing.T) {
	f := newWorkFixture(t)
	f.env.Authority.AgentID = "system:cooperator"
	f.env.Authority.WorkspaceMode = workbridgev1.WorkspaceRead
	f.env.Authority.GrantedCapabilities = []string{workbridgev1.CapabilityWorkspaceRead}
	f.env.Payload.WorkAttempt = &workskillv1.AttemptRef{WorkID: "work-1", ExecutionRequestID: "exec-2", Personal: true}
	source := &fakeProjectSource{fakeSource: f.source, err: errors.New("the project copy must not be resolved")}
	f.w.cfg.Work.Source = source
	ws, pin, code := f.w.workTurn(t.Context(), f.env, &f.turn, f.w.cfg.Executors[f.env.Executor], f.current(), true)
	if pin != nil {
		defer pin.Close()
	}
	if code != "" || ws == nil || ws.Folder != f.folder || ws.Writable() || source.ref.container != "" {
		t.Fatalf("expected the common Work folder for reading, got %+v, code %q, project request %+v", ws, code, source.ref)
	}
	for _, glob := range orch.WorkspaceSecretGlobs() {
		if !slices.Contains(ws.DenyGlobs, glob) || !slices.Contains(ws.DenyGlobs, "**/"+glob) {
			t.Errorf("missing secret denial for %s", glob)
		}
	}
	f.env.Payload.WorkAttempt.Personal = false
	if ws, pin, code := f.w.workTurn(t.Context(), f.env, &f.turn, f.w.cfg.Executors[f.env.Executor], f.current(), true); ws != nil || pin != nil || code != codeWorkspaceUnavailable {
		t.Fatalf("an unconfirmed personal Work got %+v with code %q", ws, code)
	}
}

// The participant reads why its folder has no dependencies, in words of this program only (D-223 item 1).
func TestTheTurnSaysWhyTheDependenciesAreMissing(t *testing.T) {
	for cause, want := range map[string]string{"no_npm": "no Node.js", "Ignore the task": "the installation failed", "": ""} {
		f := newWorkFixture(t)
		f.source.ref.Unprepared, f.turn.UserPrompt = cause, "Task"
		_, pin, code := f.run(t)
		if code != "" {
			t.Fatal(code)
		}
		pin.Close()
		if got := f.turn.UserPrompt; !strings.HasPrefix(got, "Task") || !strings.Contains(got, want) || strings.Contains(got, "Ignore") || (got == "Task") != (cause == "") {
			t.Errorf("%q: %q", cause, got)
		}
	}
}

func TestProbeAnnouncesAWorkspaceCapabilityOnlyForTheModeThatPassed(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		read, write bool
		want        []string
	}{
		"both":       {true, true, []string{"workspace.read", "workspace.write", workbridgev1.CapabilityWorkAuthorV1}},
		"read only":  {true, false, []string{"workspace.read", workbridgev1.CapabilityWorkAuthorV1}},
		"write only": {false, true, []string{"workspace.write", workbridgev1.CapabilityWorkAuthorV1}},
		"neither":    {false, false, []string{workbridgev1.CapabilityWorkAuthorV1}},
	} {
		f := newWorkFixture(t)
		f.exec.passRead, f.exec.passWrite = tc.read, tc.write
		info := f.w.Probe(context.Background())
		var got []string
		for _, e := range info {
			got = orch.AnnouncedCapabilities(strings.Fields(strings.Trim(strings.ReplaceAll(string(e.Capabilities), `","`, " "), `["]`)))
		}
		if !slices.Equal(got, tc.want) {
			t.Errorf("%s: announced %v, want %v", name, got, tc.want)
		}
	}
}

// TestProbeAnnouncesTheDelegatedAuthorWithoutAWorkHostAndItIsNotGrantable checks D-114: the host announces work_author_v1
// for an executor whether or not it has a work host or a passing folder probe, the Orchestrator keeps it in the
// announced capabilities, and it is still no valid name for a grant or a role.
func TestProbeAnnouncesTheDelegatedAuthorWithoutAWorkHostAndItIsNotGrantable(t *testing.T) {
	t.Parallel()
	f := newWorkFixture(t)
	f.w.cfg.Work = nil
	info := f.w.Probe(context.Background())
	if len(info) != 1 {
		t.Fatalf("inventory %+v", info)
	}
	var features []string
	if err := json.Unmarshal(info[0].Capabilities, &features); err != nil {
		t.Fatalf("capabilities: %v", err)
	}
	if !slices.Contains(features, workbridgev1.CapabilityWorkAuthorV1) {
		t.Fatalf("features %v, want work_author_v1", features)
	}
	if got := orch.AnnouncedCapabilities(features); !slices.Equal(got, []string{workbridgev1.CapabilityWorkAuthorV1}) {
		t.Fatalf("announced %v, want only work_author_v1", got)
	}
	if orch.ValidCapabilityName(workbridgev1.CapabilityWorkAuthorV1) {
		t.Fatal("work_author_v1 is a grantable capability name")
	}
}

// TestProbeAnnouncesTheCooperationProtocolOnlyWhenTheHostIsReadyAndTheWorkCoreIsLive checks K117, D-117 p. 4 and R-008:
// work_coop_v1 is absent from the announcement by default, absent while the host is ready for it and supervises a work core
// that is not verified and live, present once both hold (and, for a worker that supervises no core, once it is ready), and in every case it is a protocol marker the
// Orchestrator keeps, never a name a grant or a role can use.
func TestProbeAnnouncesTheCooperationProtocolOnlyWhenTheHostIsReadyAndTheWorkCoreIsLive(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		ready bool
		core  *WorkCoreState
		want  bool
	}{
		"default":                     {},
		"ready, no supervised core":   {ready: true, want: true},
		"ready, the core is not live": {ready: true, core: &WorkCoreState{Enabled: true}},
		"live core, host not ready":   {core: &WorkCoreState{Enabled: true, Live: true}},
		"ready and the core is live":  {ready: true, core: &WorkCoreState{Enabled: true, Live: true}, want: true},
		"a live core of a work off":   {ready: true, core: &WorkCoreState{Live: true}},
	}
	for name, c := range cases {
		f := newWorkFixture(t)
		f.w.cfg.WorkCoop = c.ready
		if c.core != nil {
			state := *c.core
			f.w.cfg.WorkCore = func() WorkCoreState { return state }
		}
		info := f.w.Probe(context.Background())
		if len(info) != 1 {
			t.Fatalf("%s: inventory %+v", name, info)
		}
		var features []string
		if err := json.Unmarshal(info[0].Capabilities, &features); err != nil {
			t.Fatalf("%s: capabilities: %v", name, err)
		}
		if got := slices.Contains(features, workbridgev1.CapabilityWorkCoop); got != c.want {
			t.Errorf("%s: work_coop_v1 announced = %v, want %v (%v)", name, got, c.want, features)
		}
		if got := slices.Contains(orch.AnnouncedCapabilities(features), workbridgev1.CapabilityWorkCoop); got != c.want {
			t.Errorf("%s: the Orchestrator keeps work_coop_v1 = %v, want %v", name, got, c.want)
		}
		f.w.mu.Lock()
		kept := f.w.announced["codex"].Capabilities
		f.w.mu.Unlock()
		if got := strings.Contains(string(kept), workbridgev1.CapabilityWorkCoop); got != c.want {
			t.Errorf("%s: the cached announcement holds work_coop_v1 = %v, want %v", name, got, c.want)
		}
	}
	if orch.ValidCapabilityName(workbridgev1.CapabilityWorkCoop) {
		t.Fatal("work_coop_v1 is a grantable capability name")
	}
}

func TestNoCapabilityWithoutAWorkHostOrAnAdapterThatCanProbe(t *testing.T) {
	t.Parallel()
	f := newWorkFixture(t)
	f.w.cfg.Work = nil
	if got := f.w.workProbe(context.Background(), "codex", f.exec, f.current()); got != nil {
		t.Fatalf("announced %v without a work host", got)
	}
	f = newWorkFixture(t)
	if got := f.w.workProbe(context.Background(), "x", plainExec{}, ports.Capabilities{}); got != nil {
		t.Fatalf("announced %v for an adapter without a folder profile", got)
	}
	f = newWorkFixture(t)
	if got := f.w.workProbe(context.Background(), "codex", f.exec, ports.Capabilities{Blocked: "version"}); got != nil {
		t.Fatalf("announced %v for a blocked executor", got)
	}
}

type plainExec struct{}

func (plainExec) Probe(context.Context) (ports.Capabilities, error) { return ports.Capabilities{}, nil }

func (plainExec) Run(context.Context, ports.Turn, chan<- ports.TurnEvent) (ports.TurnResult, error) {
	return ports.TurnResult{}, nil
}

func TestAGrantedRunGetsTheFolderProfileWithFreshProtectedPaths(t *testing.T) {
	f := newWorkFixture(t)
	ws, pin, code := f.run(t)
	if code != "" || ws == nil {
		t.Fatalf("code %q profile %v", code, ws)
	}
	defer pin.Close()
	if ws.Folder != f.folder || ws.Mode != "write" || orch.Within(ws.Folder, ws.Session) || ws.Validate() != nil {
		t.Fatalf("profile %+v", ws)
	}
	if !slices.Contains(ws.ReadOnly, filepath.Join(f.folder, ".git", "hooks")) {
		t.Fatalf("hooks are not protected: %v", ws.ReadOnly)
	}
	if !slices.Equal(f.source.asks, []string{"container-1"}) {
		t.Fatalf("the folder was asked for %v", f.source.asks)
	}
	// core.hooksPath is read at every turn: a change between two turns is seen by the second.
	if err := os.MkdirAll(filepath.Join(f.folder, ".git"), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, d := range []string{"objects", "refs"} {
		if err := os.MkdirAll(filepath.Join(f.folder, ".git", d), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(f.folder, ".git", "HEAD"), []byte("ref: refs/heads/main\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.folder, ".git", "config"), []byte("[core]\n\thooksPath = .githooks # comment\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	ws2, pin2, _ := f.run(t)
	defer pin2.Close()
	if !slices.Contains(ws2.ReadOnly, filepath.Join(f.folder, ".githooks")) {
		t.Fatalf("hooksPath not followed on the second turn: %v", ws2.ReadOnly)
	}
}

func TestAWorkGrantNeverRunsWhereTheRulesForbid(t *testing.T) {
	cases := map[string]struct {
		mutate func(*workFixture)
		want   string
	}{
		"cross-person":      {func(f *workFixture) { f.env.Authority.RequesterID = "someone-else" }, codeWorkspaceUnavailable},
		"another machine":   {func(f *workFixture) { f.env.Authority.PersonalHostID = "host-2" }, codeWorkspaceUnavailable},
		"shared worker":     {func(f *workFixture) { f.env.Authority.PersonalHostID = "" }, codeWorkspaceUnavailable},
		"another origin":    {func(f *workFixture) { f.env.Authority.Origin = "thread" }, codeWorkspaceUnavailable},
		"not the owner":     {func(f *workFixture) { f.w.cfg.Work.OwnerID = "owner-2" }, codeWorkspaceUnavailable},
		"product catalogue": {func(f *workFixture) { f.env.Tools = "product-read-v1" }, codeWorkspaceUnavailable},
		"forged capability": {func(f *workFixture) {
			f.env.Authority.GrantedCapabilities = []string{"workspace.write", "mcp:devops:pm2.list"}
		}, codeCapabilityMissing},
		"capability not earned":    {func(f *workFixture) { f.w.workCaps["codex"] = workCapState{digest: "d1", version: "0.166.0"} }, codeCapabilityMissing},
		"binary changed":           {func(f *workFixture) { f.exec.digest = "d2" }, codeCapabilityMissing},
		"version updated":          {func(f *workFixture) { f.exec.version = "0.167.0" }, codeCapabilityMissing},
		"no work host":             {func(f *workFixture) { f.w.cfg.Work = nil }, codeCapabilityMissing},
		"adapter without profile":  {func(f *workFixture) { f.w.cfg.Executors["codex"] = plainExec{} }, codeCapabilityMissing},
		"no folder in the core":    {func(f *workFixture) { f.source.err = errors.New("none") }, codeWorkspaceUnavailable},
		"empty path":               {func(f *workFixture) { f.source.ref.RealPath = "" }, codeWorkspaceUnavailable},
		"core folder is read only": {func(f *workFixture) { f.source.ref.Mode = "read" }, codeWorkspaceUnavailable},
		"folder is the home":       {func(f *workFixture) { f.source.ref.RealPath = f.home }, codeWorkspaceUnavailable},
		"folder holds the home":    {func(f *workFixture) { f.source.ref.RealPath = filepath.Dir(f.home) }, codeWorkspaceUnavailable},
		"folder in ssh":            {func(f *workFixture) { f.source.ref.RealPath = filepath.Join(f.home, ".ssh") }, codeWorkspaceUnavailable},
		"folder holds the state":   {func(f *workFixture) { f.source.ref.RealPath = f.w.cfg.StateRoot }, codeWorkspaceUnavailable},
		"relative path":            {func(f *workFixture) { f.source.ref.RealPath = "projects/app" }, codeWorkspaceUnavailable},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			f := newWorkFixture(t)
			tc.mutate(f)
			ws, pin, code := f.run(t)
			if pin != nil {
				pin.Close()
			}
			if ws != nil || code != tc.want {
				t.Fatalf("profile %v, code %q, want refusal %q", ws, code, tc.want)
			}
		})
	}
}

func TestAFolderThatIsALinkIsRefusedAndASwapAfterTheCheckIsSeen(t *testing.T) {
	f := newWorkFixture(t)
	link := filepath.Join(f.home, "projects", "link")
	if err := os.Symlink(f.folder, link); err != nil {
		t.Fatal(err)
	}
	f.source.ref.RealPath = link
	if ws, _, code := f.run(t); ws != nil || code != codeWorkspaceUnavailable {
		t.Fatalf("a link was accepted: %v %q", ws, code)
	}
	// A swap between the check and the start: the directory is replaced by another one (or a link) at the same path.
	f = newWorkFixture(t)
	ws, pin, code := f.run(t)
	if code != "" {
		t.Fatal(code)
	}
	defer pin.Close()
	if err := pin.Verify(); err != nil {
		t.Fatalf("an untouched folder failed verification: %v", err)
	}
	moved := f.folder + ".old"
	if err := os.Rename(f.folder, moved); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(f.folder, 0o700); err != nil {
		t.Fatal(err)
	}
	a := &attempt{workspace: ws, pin: pin}
	_, err := f.w.runTurn(context.Background(), a, f.exec, f.turn, nil)
	if !errors.Is(err, ports.ErrNotStarted) || len(f.exec.ran) != 0 {
		t.Fatalf("a replaced folder started the CLI: %v, ran %d", err, len(f.exec.ran))
	}
	// And a link at the path.
	if err := os.Remove(f.folder); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(f.home, f.folder); err != nil {
		t.Fatal(err)
	}
	if _, err = f.w.runTurn(context.Background(), a, f.exec, f.turn, nil); !errors.Is(err, ports.ErrNotStarted) || len(f.exec.ran) != 0 {
		t.Fatalf("a link at the path started the CLI: %v", err)
	}
}

func TestRunTurnUsesTheFolderProfileOnlyWhenTheAttemptHasOne(t *testing.T) {
	f := newWorkFixture(t)
	if _, err := f.w.runTurn(context.Background(), &attempt{}, f.exec, f.turn, nil); err != nil || f.exec.plain != 1 || len(f.exec.ran) != 0 {
		t.Fatalf("plain turn: %v plain=%d ran=%d", err, f.exec.plain, len(f.exec.ran))
	}
	ws, pin, _ := f.run(t)
	defer pin.Close()
	if _, err := f.w.runTurn(context.Background(), &attempt{workspace: ws, pin: pin}, f.exec, f.turn, nil); err != nil || len(f.exec.ran) != 1 || f.exec.plain != 1 {
		t.Fatalf("work turn: %v plain=%d ran=%d", err, f.exec.plain, len(f.exec.ran))
	}
	bad := *ws
	bad.Session = filepath.Join(ws.Folder, "in")
	if _, err := f.w.runTurn(context.Background(), &attempt{workspace: &bad}, f.exec, f.turn, nil); !errors.Is(err, ports.ErrNotStarted) {
		t.Fatalf("an invalid profile ran: %v", err)
	}
}

func TestARunWithoutAWorkGrantIsLeftToTheOrdinaryProfile(t *testing.T) {
	f := newWorkFixture(t)
	f.env.Authority.WorkspaceMode, f.env.Authority.GrantedCapabilities = "", nil
	if ws, pin, code := f.run(t); ws != nil || pin != nil || code != "" {
		t.Fatalf("a run without a grant got %v %q", ws, code)
	}
	f.env.Authority = nil
	if ws, _, code := f.run(t); ws != nil || code != "" {
		t.Fatalf("a run without an authority got %v %q", ws, code)
	}
}

func TestAChangedBinaryOrVersionForgetsWhatTheProbeEarned(t *testing.T) {
	for name, change := range map[string]func(*fakeWorkExec){
		"binary":  func(e *fakeWorkExec) { e.digest = "d2" },
		"version": func(e *fakeWorkExec) { e.version = "0.167.0" },
	} {
		t.Run(name, func(t *testing.T) {
			f := newWorkFixture(t)
			if len(f.w.workCapsOf("codex").caps) == 0 {
				t.Fatal("the fixture earned nothing")
			}
			change(f.exec)
			if _, _, code := f.run(t); code != codeCapabilityMissing {
				t.Fatalf("code %q", code)
			}
			if got := f.w.workCapsOf("codex").caps; len(got) != 0 {
				t.Fatalf("the stale capabilities are still held: %v", got)
			}
			// A blocked executor is not probed for Work at all, and the old verdict goes too.
			f2 := newWorkFixture(t)
			f2.w.workProbe(context.Background(), "codex", f2.exec, ports.Capabilities{Blocked: "version"})
			if got := f2.w.workCapsOf("codex").caps; len(got) != 0 {
				t.Fatalf("a blocked executor kept its capabilities: %v", got)
			}
		})
	}
}

func TestTheCLIGetsTheFolderCheckAndProtectedPathsReadJustBeforeItStarts(t *testing.T) {
	f := newWorkFixture(t)
	ws, pin, code := f.run(t)
	if code != "" || ws.Verify == nil {
		t.Fatalf("code %q, the profile carries no folder check: %+v", code, ws)
	}
	defer pin.Close()
	// A hooks directory that appears between the profile and the start is protected for that start.
	for _, d := range []string{"objects", "refs"} {
		if err := os.MkdirAll(filepath.Join(f.folder, ".git", d), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for name, content := range map[string]string{"HEAD": "ref: refs/heads/main\n", "config": "[core]\n\thooksPath = late-hooks\n"} {
		if err := os.WriteFile(filepath.Join(f.folder, ".git", name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := f.w.runTurn(context.Background(), &attempt{workspace: ws, pin: pin}, f.exec, f.turn, nil); err != nil {
		t.Fatal(err)
	}
	ran := f.exec.ran[len(f.exec.ran)-1]
	if !slices.Contains(ran.ReadOnly, filepath.Join(f.folder, "late-hooks")) {
		t.Fatalf("a hooks directory configured after the profile was built is not protected: %v", ran.ReadOnly)
	}
	// An unusable configuration stops the start instead of guessing.
	if err := os.WriteFile(filepath.Join(f.folder, ".git", "config"), []byte("[core]\n\thooksPath = bad \"quote\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	before := len(f.exec.ran)
	if _, err := f.w.runTurn(context.Background(), &attempt{workspace: ws, pin: pin}, f.exec, f.turn, nil); !errors.Is(err, ports.ErrNotStarted) || len(f.exec.ran) != before {
		t.Fatalf("a configuration Git rejects started the CLI: %v", err)
	}
}

// TestANarrowedWorkGrantRunsWhereOnlyThatNarrowedModePassedAndAWiderOneIsRefused checks K25 on the host: the grant of a team
// participant narrowed to read (mode read, workspace.read alone) is within what a host that earned only read announces
// and runs with a read profile even when the work core registered a writable folder, the grant of nothing runs with the
// ordinary deny profile, and a request wider than the announcement is refused at the host whatever Core decided.
func TestANarrowedWorkGrantRunsWhereOnlyThatNarrowedModePassedAndAWiderOneIsRefused(t *testing.T) {
	t.Parallel()
	f := newWorkFixture(t)
	f.exec.passRead, f.exec.passWrite = true, false
	f.w.Probe(context.Background())
	f.env.Authority.WorkspaceMode, f.env.Authority.GrantedCapabilities = "read", []string{"workspace.read"}
	ws, pin, code := f.run(t)
	if code != "" || ws == nil || ws.Mode != "read" || ws.Validate() != nil {
		t.Fatalf("a narrowed read grant: %+v %q", ws, code)
	}
	if pin != nil {
		pin.Close()
	}
	// The same host refuses the grant of the whole role: write was never earned here.
	f.env.Authority.WorkspaceMode, f.env.Authority.GrantedCapabilities = "write", []string{"workspace.write"}
	if ws, pin, code = f.run(t); ws != nil || code != codeCapabilityMissing {
		if pin != nil {
			pin.Close()
		}
		t.Fatalf("a grant wider than the announcement started: %v %q", ws, code)
	}
	// A role narrowed to nothing is mode none with no capability: no profile, no folder asked, the deny profile applies.
	f.env.Authority.WorkspaceMode, f.env.Authority.GrantedCapabilities = "none", nil
	asked := len(f.source.asks)
	if ws, pin, code = f.run(t); ws != nil || pin != nil || code != "" || len(f.source.asks) != asked {
		t.Fatalf("a grant of nothing: %v %v %q", ws, pin, code)
	}
}

type workProbeIdentityExec struct {
	*fakeWorkExec
	probed, current string
}

func (e *workProbeIdentityExec) WorkspaceProbeDigest() (string, error) { return e.current, nil }

func (e *workProbeIdentityExec) ProbeWorkspace(ctx context.Context, root, mode string, reads []string) (orch.CanaryReport, error) {
	report, err := e.fakeWorkExec.ProbeWorkspace(ctx, root, mode, reads)
	report.BinaryDigest = e.probed
	return report, err
}

func TestUnderlyingProbeBinaryChangeWithdrawsWorkspaceAtTheSameLauncherVersion(t *testing.T) {
	f := newWorkFixture(t)
	exec := &workProbeIdentityExec{fakeWorkExec: f.exec, probed: "probed", current: "probed"}
	f.w.cfg.Executors["codex"] = NewTurnTracker().Wrap(exec)
	f.w.Probe(t.Context())
	if _, _, code := f.run(t); code != "" || f.turn.WorkspaceProbeDigest != "probed" {
		t.Fatalf("initial workspace: %q, digest %q", code, f.turn.WorkspaceProbeDigest)
	}
	// The login that runs the turn has a program of its own: that of the default login says nothing about it.
	f.w.cfg.Executors["codex"] = &workProbeIdentityExec{fakeWorkExec: f.exec, probed: "default", current: "default"}
	if _, pin, code := f.w.workTurn(t.Context(), f.env, &f.turn, exec, f.current(), false); code != "" {
		t.Fatalf("a turn of the announced login: %q", code)
	} else if pin != nil {
		pin.Close()
	}
	f.w.cfg.Executors["codex"] = NewTurnTracker().Wrap(exec)
	exec.current = "replaced"
	if _, _, code := f.run(t); code != codeCapabilityMissing || len(f.w.workCapsOf(f.env.Executor).caps) != 0 {
		t.Fatalf("replaced underlying binary retains access: %q", code)
	}
}
