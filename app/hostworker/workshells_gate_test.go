package hostworker

import (
	"context"
	"errors"
	"os"
	"slices"
	"sync"
	"testing"
	"time"

	orch "github.com/shanja-glinka/agent-threads/services/main/internal/domain/orchestration"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
)

// fakeGate is the work core of the test: it answers the reserve and records every call in order.
type fakeGate struct {
	mu          sync.Mutex
	calls       []string
	deny        string
	state       string // the state State answers; empty means reserved
	settleState string // what a live settle answers; empty means live
	reported    [][]string
}

func (g *fakeGate) Reserve(_ context.Context, _, _, _, _ string) (ShellGrant, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.calls = append(g.calls, "reserve")
	if g.deny != "" {
		return ShellGrant{Reason: g.deny}, nil
	}
	return ShellGrant{Granted: true, Generation: 1, State: shellReserved}, nil
}

func (g *fakeGate) Settle(_ context.Context, _, _, outcome string) (string, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.calls = append(g.calls, "settle:"+outcome)
	if outcome == shellLive && g.settleState != "" {
		return g.settleState, nil
	}
	return outcome, nil
}

func (g *fakeGate) State(context.Context, string, string) (string, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.calls = append(g.calls, "state")
	if g.state != "" {
		return g.state, nil
	}
	return shellReserved, nil
}

func (g *fakeGate) Report(_ context.Context, _ string, names []string) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.calls = append(g.calls, "report")
	g.reported = append(g.reported, names)
	return nil
}

// gateRuntime is the pane runtime of the test with the list of sessions and a hook that runs inside Start.
type gateRuntime struct {
	*shellRuntime
	alive   []string
	onStart func()
	failing bool
}

func (r *gateRuntime) List(context.Context) ([]orch.LiveWorkSession, error) {
	out := make([]orch.LiveWorkSession, 0, len(r.alive))
	for _, k := range r.alive {
		out = append(out, orch.LiveWorkSession{Key: k, Alive: true})
	}
	return out, nil
}

func (r *gateRuntime) Start(ctx context.Context, s ports.WorkSessionSpec) error {
	if r.onStart != nil {
		r.onStart()
	}
	if r.failing {
		return errors.New("tmux failed")
	}
	return r.shellRuntime.Start(ctx, s)
}

func gated(t *testing.T, gate *fakeGate) (*WorkSessions, *gateRuntime) {
	t.Helper()
	src := &shellSource{mode: workbridgev1.WorkspaceWrite, generation: 1}
	m, rt, _ := newShellSessions(t, src, true)
	grt := &gateRuntime{shellRuntime: rt}
	m.cfg.Runtime = grt
	m.cfg.Shells.Gate = gate
	return m, grt
}

func TestShellStartTakesTheFolderBeforeThePaneAndSettlesLiveAfterIt(t *testing.T) {
	t.Parallel()
	gate := &fakeGate{}
	m, rt := gated(t, gate)
	intentDuringStart := false
	rt.onStart = func() {
		_, err := os.Stat(m.intentPath(shellArgs(0).Key))
		intentDuringStart = err == nil
		if !slices.Equal(gate.calls, []string{"reserve", "state"}) {
			t.Errorf("before the pane the host reserved and looked: %v", gate.calls)
		}
	}
	if reason := m.startShell(t.Context(), shellArgs(0)); reason != "" {
		t.Fatalf("start: %q", reason)
	}
	if !intentDuringStart {
		t.Fatal("the intent is on the disk before tmux is asked")
	}
	if !slices.Equal(gate.calls, []string{"reserve", "state", "settle:live"}) {
		t.Fatalf("calls: %v", gate.calls)
	}
	if _, err := os.Stat(m.intentPath(shellArgs(0).Key)); !os.IsNotExist(err) {
		t.Fatal("the intent goes after the core has the answer")
	}
}

func TestShellStartWithoutAGrantCreatesNoPane(t *testing.T) {
	t.Parallel()
	gate := &fakeGate{deny: "folder_unavailable"}
	m, rt := gated(t, gate)
	if got := m.startShell(t.Context(), shellArgs(0)); got != reasonShellWorkspace || len(rt.started) != 0 {
		t.Fatalf("denied start: %q %v", got, rt.started)
	}
}

func TestShellStartSeesAWithdrawalBeforeAndAfterThePaneAndAnswersClosedOrCancelled(t *testing.T) {
	t.Parallel()
	before := &fakeGate{state: shellRevoking}
	m, rt := gated(t, before)
	if got := m.startShell(t.Context(), shellArgs(0)); got != reasonShellGeneration || len(rt.started) != 0 {
		t.Fatalf("withdrawn before: %q %v", got, rt.started)
	}
	if !slices.Contains(before.calls, "settle:cancelled") {
		t.Fatalf("the host answers cancelled: %v", before.calls)
	}
	after := &fakeGate{settleState: shellRevoking}
	m2, rt2 := gated(t, after)
	if got := m2.startShell(t.Context(), shellArgs(0)); got != reasonShellGeneration || len(rt2.stopped) != 1 {
		t.Fatalf("withdrawn after: %q stopped=%v", got, rt2.stopped)
	}
	if !slices.Contains(after.calls, "settle:closed") {
		t.Fatalf("the host answers closed: %v", after.calls)
	}
}

func TestShellStartFailureSettlesCancelled(t *testing.T) {
	t.Parallel()
	gate := &fakeGate{}
	m, rt := gated(t, gate)
	rt.failing = true
	if got := m.startShell(t.Context(), shellArgs(0)); got != reasonShellStart {
		t.Fatalf("%q", got)
	}
	if !slices.Contains(gate.calls, "settle:cancelled") {
		t.Fatalf("calls: %v", gate.calls)
	}
	if _, err := os.Stat(m.intentPath(shellArgs(0).Key)); !os.IsNotExist(err) {
		t.Fatal("no intent stays after a start that failed in the same run")
	}
}

func TestAnIntentFoundAfterARestartIsLiveUnknownOrCancelledByTheBoot(t *testing.T) {
	for name, tc := range map[string]struct {
		alive   bool
		boot    time.Time
		outcome string
	}{
		"a session exists":                    {alive: true, boot: time.Unix(1, 0), outcome: "settle:live"},
		"no session in the same boot":         {alive: false, boot: time.Unix(1, 0), outcome: "settle:unknown"},
		"the intent is older than the system": {alive: false, boot: time.Now().Add(time.Hour), outcome: "settle:cancelled"},
	} {
		t.Run(name, func(t *testing.T) {
			gate := &fakeGate{}
			m, rt := gated(t, gate)
			args := shellArgs(0)
			if err := m.writeIntent(shellIntent{ReserveID: args.SessionID, ContainerID: args.ContainerID, Key: args.Key, AtUnix: time.Now().Unix()}); err != nil {
				t.Fatal(err)
			}
			if tc.alive {
				rt.alive = []string{args.Key}
			}
			old := bootTimeFn
			bootTimeFn = func() (time.Time, error) { return tc.boot, nil }
			defer func() { bootTimeFn = old }()
			m.recoverIntents(t.Context())
			if !slices.Equal(gate.calls, []string{tc.outcome}) {
				t.Fatalf("calls: %v, want %s", gate.calls, tc.outcome)
			}
			_, err := os.Stat(m.intentPath(args.Key))
			if gone := os.IsNotExist(err); gone != (tc.outcome != "settle:unknown") {
				t.Fatalf("an unknown outcome keeps its intent and the others drop it: gone=%v", gone)
			}
		})
	}
}

func TestAShellThatEndedByItselfIsSettledClosedAndLiveOnesAreReported(t *testing.T) {
	t.Parallel()
	gate := &fakeGate{}
	m, rt := gated(t, gate)
	if reason := m.startShell(t.Context(), shellArgs(0)); reason != "" {
		t.Fatal(reason)
	}
	rt.alive = []string{shellArgs(0).Key}
	gate.calls = nil
	m.settleEndedShells(t.Context())
	if !slices.Equal(gate.calls, []string{"report"}) || !slices.Equal(gate.reported[0], []string{shellArgs(0).Key}) {
		t.Fatalf("live shell: %v %v", gate.calls, gate.reported)
	}
	rt.alive = nil
	gate.calls = nil
	m.settleEndedShells(t.Context())
	if !slices.Equal(gate.calls, []string{"settle:closed"}) || m.isShell(shellArgs(0).Key) {
		t.Fatalf("ended shell: %v", gate.calls)
	}
}

// stopFailingRuntime is the pane runtime whose stop is not proven.
type stopFailingRuntime struct{ *gateRuntime }

func (r *stopFailingRuntime) Stop(context.Context, string) error {
	return errors.New("stop not proven")
}

func TestAnUnprovenStopOfAShellKeepsTheReserveAndSendsNoClosed(t *testing.T) {
	t.Parallel()
	gate := &fakeGate{}
	m, rt := gated(t, gate)
	src := m.cfg.Shells.Host.Source.(*shellSource)
	if reason := m.startShell(t.Context(), shellArgs(0)); reason != "" {
		t.Fatal(reason)
	}
	rt.alive = []string{shellArgs(0).Key}
	m.cfg.Runtime = &stopFailingRuntime{rt}
	gate.calls = nil
	src.rebind() // the folder binding changed: the watch stops the shell
	m.watchShellsOnce(t.Context())
	if slices.Contains(gate.calls, "settle:closed") {
		t.Fatalf("a stop that is not proven must not free the reserve: %v", gate.calls)
	}
	if !m.isShell(shellArgs(0).Key) {
		t.Fatal("the shell stays known so the next look stops it again")
	}
	// The stop works on the next look: only then the core hears closed.
	m.cfg.Runtime = rt
	rt.alive = nil
	m.watchShellsOnce(t.Context())
	if !slices.Contains(gate.calls, "settle:closed") || m.isShell(shellArgs(0).Key) {
		t.Fatalf("after the proven stop: %v", gate.calls)
	}
}

// TestAnUnknownStartStaysWatchedUntilItsSessionEndsAndIsThenClosed (IMPL-071, D-143): a start that failed with the session still there is
// unknown; the reconciliation finds the session live and the shell stays under the watch (also when the program restarted and the
// map is empty), and when the session ends the watch settles closed and the reserve is released.
func TestAnUnknownStartStaysWatchedUntilItsSessionEndsAndIsThenClosed(t *testing.T) {
	for name, restart := range map[string]bool{"same run": false, "after a restart": true} {
		t.Run(name, func(t *testing.T) {
			gate := &fakeGate{}
			m, rt := gated(t, gate)
			key := shellArgs(0).Key
			rt.failing = true
			rt.onStart = func() { rt.alive = []string{key} }
			if got := m.startShell(t.Context(), shellArgs(0)); got != reasonShellStart {
				t.Fatalf("%q", got)
			}
			if !m.isShell(key) {
				t.Fatal("an unknown start stays under the watch")
			}
			if restart {
				m.mu.Lock()
				clear(m.shells)
				m.mu.Unlock()
			}
			gate.calls = nil
			m.watchShellsOnce(t.Context())
			if !slices.Contains(gate.calls, "settle:live") || !m.isShell(key) {
				t.Fatalf("the reconciliation finds it live and keeps it watched: %v", gate.calls)
			}
			if _, err := os.Stat(m.intentPath(key)); !os.IsNotExist(err) {
				t.Fatal("a live shell drops its intent")
			}
			rt.alive = nil
			gate.calls = nil
			m.watchShellsOnce(t.Context())
			if !slices.Contains(gate.calls, "settle:closed") || m.isShell(key) {
				t.Fatalf("an ended session is closed by the watch: %v", gate.calls)
			}
		})
	}
}

func TestAStartThatFailedWithASessionStillThereStaysUnknown(t *testing.T) {
	t.Parallel()
	gate := &fakeGate{}
	m, rt := gated(t, gate)
	rt.failing = true
	rt.onStart = func() { rt.alive = []string{shellArgs(0).Key} } // tmux made the session, then reported a failure
	if got := m.startShell(t.Context(), shellArgs(0)); got != reasonShellStart {
		t.Fatalf("%q", got)
	}
	if slices.Contains(gate.calls, "settle:cancelled") || slices.Contains(gate.calls, "settle:closed") || !slices.Contains(gate.calls, "settle:unknown") {
		t.Fatalf("an unknown start keeps the reserve: %v", gate.calls)
	}
	if _, err := os.Stat(m.intentPath(shellArgs(0).Key)); err != nil {
		t.Fatal("the intent stays for the next look")
	}
}
