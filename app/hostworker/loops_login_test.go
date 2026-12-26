package hostworker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	orch "github.com/shanja-glinka/agent-threads/services/main/internal/domain/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/providerlogins"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/loopv1"
)

// liveLoginB is the ID of the second Codex login of the live loop tests.
const liveLoginB = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"

// binLauncher is a launcher of fake servers that remembers the binary of each server it launched. Its servers guard turn/steer too, as the
// Codex app-server does: every transport operation of a live turn goes through the write barrier.
type binLauncher struct {
	fakeServerLauncher
	binsMu sync.Mutex
	bins   []string
	// distinct gives the n-th server the id prefix "p<n>-", as the app-servers of two logins never share thread or turn ids.
	distinct bool
}

func (l *binLauncher) Launch(ctx context.Context, spec ports.AgentServerSpec) (ports.AgentServer, error) {
	l.binsMu.Lock()
	l.bins = append(l.bins, spec.Bin)
	n := len(l.bins)
	l.binsMu.Unlock()
	srv, err := l.fakeServerLauncher.Launch(ctx, spec)
	if guarded, ok := srv.(guardedServer); ok {
		if l.distinct {
			guarded.mu.Lock()
			guarded.prefix = fmt.Sprintf("p%d-", n)
			guarded.mu.Unlock()
		}
		return steerGuardedServer{guarded}, err
	}
	return srv, err
}

// steerGuardedServer is a guarded fake server whose steer is a protected write as well.
type steerGuardedServer struct{ guardedServer }

func (s steerGuardedServer) SteerTurn(ctx context.Context, thread, expected string, in ports.TurnInput) (string, error) {
	if err := fakeGuardedWrite(ctx, loopv1.WriteTurnSteer); err != nil {
		return "", err
	}
	return s.fakeAgentServer.SteerTurn(ctx, thread, expected, in)
}

func (l *binLauncher) binaries() []string {
	l.binsMu.Lock()
	defer l.binsMu.Unlock()
	return append([]string(nil), l.bins...)
}

// liveLoginFixture is a live loop on a computer with two Codex logins: its default one, which runs the server the loop always had, and
// the command login codex-work, whose server runs its own binary. The default login comes first.
type liveLoginFixture struct {
	*loopFixture
	reg      *LoginRegistry
	launcher *binLauncher
	def      providerlogins.Login
}

func newLiveLoginFixture(t *testing.T) *liveLoginFixture {
	t.Helper()
	return newLiveLoginsFixture(t, false)
}

// liveLoginC is the third login of the fixture with three logins: codex-work-2.
const liveLoginC = "cccccccccccccccccccccccccccccccc"

// newLiveLoginsFixture is the live loop with the default login and codex-work, and with codex-work-2 after them when third is true.
func newLiveLoginsFixture(t *testing.T, third bool) *liveLoginFixture {
	t.Helper()
	reg, err := OpenLoginRegistry(LoginRegistryConfig{Root: t.TempDir(), Executors: []string{"codex"}, Log: slog.New(slog.DiscardHandler)})
	if err != nil {
		t.Fatal(err)
	}
	if err := reg.Update(func(r *providerlogins.Registry) error {
		r.Logins = append(r.Logins, providerlogins.Login{ID: liveLoginB, Executor: "codex", Kind: providerlogins.KindCommand, Label: "codex-work", Generation: 1, Enabled: true})
		if third {
			r.Logins = append(r.Logins, providerlogins.Login{ID: liveLoginC, Executor: "codex", Kind: providerlogins.KindCommand, Label: "codex-work-2", Generation: 1, Enabled: true})
		}
		r.Revision++
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	launcher := &binLauncher{}
	f := &liveLoginFixture{reg: reg, launcher: launcher, def: reg.Logins("codex")[0]}
	f.loopFixture = newLoopFixtureWith(t, "", 0, nil, func(cfg *AssistantLoopsConfig) { cfg.Launcher = launcher })
	f.loops.WithLogins(reg.Routes(), func(_ context.Context, _ string, login providerlogins.Login) (ports.AgentServerSpec, func() error, error) {
		switch login.ID {
		case liveLoginB:
			return ports.AgentServerSpec{Bin: "/bin/codex-work"}, nil, nil
		case liveLoginC:
			return ports.AgentServerSpec{Bin: "/bin/codex-work-2"}, nil, nil
		}
		return ports.AgentServerSpec{}, nil, errors.New("no server for this login")
	})
	return f
}

// failTurn ends the running turn of thread on the server as a failed turn with the typed cause.
func failTurn(srv *fakeAgentServer, thread string, kind ports.ErrorKind) {
	srv.mu.Lock()
	turn := srv.active[thread]
	delete(srv.active, thread)
	srv.mu.Unlock()
	srv.events <- ports.AgentEvent{Kind: ports.AgentTurnCompleted, ThreadID: thread, TurnID: turn, Status: "failed", ErrorKind: kind}
}

// liveMark returns the login the report marks as the one the live loop uses, "" when it marks none.
func liveMark(reg *LoginRegistry) string {
	for _, ex := range reg.Report() {
		for _, item := range ex.Items {
			if item.LiveLoop {
				return item.ID
			}
		}
	}
	return ""
}

// A conversation on the default login keeps its server and its state as before the logins; its turn is counted on the login while it
// runs and once it ends, and the report marks the login the live loop uses.
func TestLiveTurnOnTheDefaultLoginKeepsItsPathsAndIsCountedOnce(t *testing.T) {
	f := newLiveLoginFixture(t)
	f.send(t, loopArgs("s1", "c1", 1, "d1"))
	eventually(t, "delivered", func() bool { return f.status("c1") == loopv1.StatusDelivered })
	if got := f.launcher.binaries(); len(got) != 1 || got[0] != "/bin/codex" {
		t.Fatalf("servers launched %v, want the one the loop always had", got)
	}
	if n := f.reg.Active(f.def.ID); n != 1 {
		t.Fatalf("running turns on the default login = %d, want 1", n)
	}
	if mark := liveMark(f.reg); mark != f.def.ID {
		t.Fatalf("the report marks %q as the live login, want the default login", mark)
	}
	f.launcher.last().finish("thread-1", "")
	eventually(t, "done", func() bool { return f.status("c1") == loopv1.StatusDone })
	eventually(t, "the count ends", func() bool { return f.reg.Active(f.def.ID) == 0 })
	s := f.loops.sessions["s1"]
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.st.LoginID != "" || s.st.LoginGeneration != 0 {
		t.Fatalf("a thread on the default login kept login %q generation %d, want the state of before the logins", s.st.LoginID, s.st.LoginGeneration)
	}
}

// A conversation of Claude has no circle of logins, but what the provider says of the computer's own login is recorded all the same
// (IMPL-129): a rejected sign-in is no longer an unchecked one, the next turn is still tried, and its answer makes the login ready. The
// logins of the other provider take no part.
func TestALiveClaudeTurnRecordsItsOutcomeOnTheComputersLogin(t *testing.T) {
	reg, err := OpenLoginRegistry(LoginRegistryConfig{Root: t.TempDir(), Executors: []string{"claude", "codex"}, Log: slog.New(slog.DiscardHandler)})
	if err != nil {
		t.Fatal(err)
	}
	def := reg.Logins("claude")[0]
	launcher := &binLauncher{distinct: true}
	f := newLoopFixtureWith(t, "", 0, nil, func(cfg *AssistantLoopsConfig) {
		cfg.Backends = map[string]AssistantBackend{"claude": {Launcher: launcher, Server: func(context.Context, string) (ports.AgentServerSpec, func() error, error) {
			return ports.AgentServerSpec{Bin: "/bin/claude"}, nil, nil
		}}}
	})
	f.loops.WithLogins(reg.Routes(), func(context.Context, string, providerlogins.Login) (ports.AgentServerSpec, func() error, error) {
		return ports.AgentServerSpec{}, nil, errors.New("no server of a login")
	})
	send := func(id string, seq int64) {
		t.Helper()
		args := loopArgs("s1", id, seq, "d1")
		args.Manifest = toolsManifest("prompt d1", "claude")
		f.send(t, args)
		eventually(t, id+" delivered", func() bool { return f.status(id) == loopv1.StatusDelivered })
	}
	send("c1", 1)
	if n := reg.Active(def.ID); n != 1 {
		t.Fatalf("running turns on the login = %d, want 1", n)
	}
	failTurn(launcher.last(), threadOf(launcher.last()), ports.ErrorKindAuthLost)
	eventually(t, "c1 undelivered", func() bool { return f.status("c1") == loopv1.StatusUndelivered })
	eventually(t, "the count ends", func() bool { return reg.Active(def.ID) == 0 })
	if st := reg.Snapshot().Health[def.ID].State; st != providerlogins.StateNeedsLogin {
		t.Fatalf("health after a rejected sign-in = %q", st)
	}
	send("c2", 2)
	srv := launcher.last()
	srv.finish(threadOf(srv), "")
	eventually(t, "c2 done", func() bool { return f.status("c2") == loopv1.StatusDone })
	eventually(t, "the login is ready", func() bool { return reg.Snapshot().Health[def.ID].State == providerlogins.StateReady })
	if h := reg.Snapshot().Health[reg.Logins("codex")[0].ID]; h.State != "" {
		t.Fatalf("the login of the other provider changed: %+v", h)
	}
}

// A limit that ends a live turn limits its login, and the next input of the conversation opens a new thread on the next login, on that
// login's own server; the login the report marks and the count follow it (IMPL-084 D-192 §8, r6 item 7).
func TestLiveRateLimitMovesTheNextConversationToTheNextLogin(t *testing.T) {
	f := newLiveLoginFixture(t)
	f.send(t, loopArgs("s1", "c1", 1, "d1"))
	eventually(t, "c1 delivered", func() bool { return f.status("c1") == loopv1.StatusDelivered })
	// The turn started a tool call, so it stays on its login and ends unknown; the next input moves.
	markActed(f, "c1")
	failTurn(f.launcher.last(), "thread-1", ports.ErrorKindRateLimit)
	eventually(t, "c1 unknown", func() bool { return f.status("c1") == loopv1.StatusOutcomeUnknown })
	eventually(t, "the count ends", func() bool { return f.reg.Active(f.def.ID) == 0 })
	if st := f.reg.Snapshot().Health[f.def.ID].State; st != providerlogins.StateLimited {
		t.Fatalf("default login health = %q after a live rate limit, want limited", st)
	}

	f.send(t, loopArgs("s1", "c2", 2, "d1"))
	eventually(t, "c2 delivered", func() bool { return f.status("c2") == loopv1.StatusDelivered })
	if got := f.launcher.binaries(); len(got) != 2 || got[1] != "/bin/codex-work" {
		t.Fatalf("servers launched %v, want the second on the codex-work binary", got)
	}
	srv := f.launcher.last()
	if h := srv.history(); len(h) < 1 || h[0] == "" {
		t.Fatalf("the new server saw no new thread: %q", h)
	}
	if n := f.reg.Active(liveLoginB); n != 1 {
		t.Fatalf("running turns on codex-work = %d, want 1", n)
	}
	if mark := liveMark(f.reg); mark != liveLoginB {
		t.Fatalf("the report marks %q as the live login, want codex-work", mark)
	}
	s := f.loops.sessions["s1"]
	s.mu.Lock()
	login, generation := s.st.LoginID, s.st.LoginGeneration
	s.mu.Unlock()
	if login != liveLoginB || generation != 1 {
		t.Fatalf("the new thread's login = %q generation %d, want codex-work at generation 1", login, generation)
	}
	srv.finish("thread-1", "")
	eventually(t, "c2 done", func() bool { return f.status("c2") == loopv1.StatusDone })
	eventually(t, "the count ends", func() bool { return f.reg.Active(liveLoginB) == 0 })
	if st := f.reg.Snapshot().Health[liveLoginB].State; st != providerlogins.StateReady {
		t.Fatalf("codex-work health = %q after its trial turn completed, want ready", st)
	}
}

// setLogin changes the login with id in the registry of the fixture: switched on or off, and its health when h is not nil.
func (f *liveLoginFixture) setLogin(t *testing.T, id string, enabled bool, h *providerlogins.Health) {
	t.Helper()
	if err := f.reg.Update(func(r *providerlogins.Registry) error {
		for i := range r.Logins {
			if r.Logins[i].ID == id {
				r.Logins[i].Enabled = enabled
				if h != nil {
					nh := *h
					nh.Generation = r.Logins[i].Generation
					r.Health[id] = nh
				}
			}
		}
		r.Revision++
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

// startedWith returns whether a server of the fixture started the turn of input id with the bootstrap of a new thread: the recap first.
func (f *liveLoginFixture) startedWith(id string) (recap bool, server int) {
	f.launcher.mu.Lock()
	servers := slices.Clone(f.launcher.servers)
	f.launcher.mu.Unlock()
	for i, srv := range servers {
		srv.mu.Lock()
		in, ok := srv.inputs[id]
		srv.mu.Unlock()
		if ok {
			return strings.HasPrefix(in.Text, "boot\n\n"), i
		}
	}
	return false, -1
}

// IMPL-087 live r6, D-192 item 13: before every turn the live conversation takes the first ready login in the owner's order. The owner switched
// off the login the conversation ran on: the next turn goes to the next login, in a new thread that starts with the recap.
func TestLiveConversationLeavesALoginSwitchedOffWithTheRecap(t *testing.T) {
	f := newLiveLoginFixture(t)
	f.send(t, loopArgs("s1", "c1", 1, "d1"))
	eventually(t, "c1 delivered", func() bool { return f.status("c1") == loopv1.StatusDelivered })
	f.launcher.last().finish("thread-1", "")
	eventually(t, "c1 done", func() bool { return f.status("c1") == loopv1.StatusDone })
	f.setLogin(t, f.def.ID, false, nil)
	f.send(t, loopArgs("s1", "c2", 2, "d1"))
	eventually(t, "c2 delivered", func() bool { return f.status("c2") == loopv1.StatusDelivered })
	if bins := f.launcher.binaries(); len(bins) != 2 || bins[1] != "/bin/codex-work" {
		t.Fatalf("servers %v, want the next turn on codex-work", bins)
	}
	if recap, _ := f.startedWith("c2"); !recap {
		t.Fatal("the turn on the next login did not start a new thread with the recap")
	}
}

// IMPL-087 live r6/r7, D-232 item 2: no login can run the next turn — the one the conversation ran on is switched off, and the provider refused the
// sign-in of the other. The conversation does not go on on the switched-off login. The other is tried, since the person signs in again outside
// Breans: while it is still refused, the input ends undelivered with the typed cause; after the new sign-in the next message is answered, in a new
// program, which reads the sign-in as it is now.
func TestLiveConversationTriesALoginThatWaitsForASignIn(t *testing.T) {
	f := newLiveLoginFixture(t)
	f.launcher.distinct = true
	f.send(t, loopArgs("s1", "c1", 1, "d1"))
	eventually(t, "c1 delivered", func() bool { return f.status("c1") == loopv1.StatusDelivered })
	f.launcher.last().finish(threadOf(f.launcher.last()), "")
	eventually(t, "c1 done", func() bool { return f.status("c1") == loopv1.StatusDone })
	f.setLogin(t, f.def.ID, false, nil)
	f.setLogin(t, liveLoginB, true, &providerlogins.Health{State: providerlogins.StateNeedsLogin})
	f.send(t, loopArgs("s1", "c2", 2, "d1"))
	eventually(t, "c2 is tried on codex-work", func() bool { return f.status("c2") == loopv1.StatusDelivered })
	failTurn(f.launcher.last(), threadOf(f.launcher.last()), ports.ErrorKindAuthLost)
	eventually(t, "c2 ends", func() bool { return f.status("c2") == loopv1.StatusUndelivered })
	eventually(t, "c2 is reported", func() bool { return f.reports.last("c2").Status == loopv1.StatusUndelivered })
	if got := f.reports.last("c2").Reason; got != "provider_logins_exhausted:needs_login" {
		t.Fatalf("c2 ended with %q, want provider_logins_exhausted:needs_login", got)
	}
	f.send(t, loopArgs("s1", "c3", 3, "d1"))
	eventually(t, "c3 delivered", func() bool { return f.status("c3") == loopv1.StatusDelivered })
	if bins := f.launcher.binaries(); !slices.Equal(bins, []string{"/bin/codex", "/bin/codex-work", "/bin/codex-work"}) {
		t.Fatalf("servers %v, want a new one of codex-work for each try", bins)
	}
	f.launcher.last().finish(threadOf(f.launcher.last()), "")
	eventually(t, "codex-work is ready again", func() bool { return f.reg.Snapshot().Health[liveLoginB].State == providerlogins.StateReady })
}

// A program whose sign-in the provider refused is replaced for the next turn, but never under a conversation that runs a turn on it or is about to.
func TestASignedOutProgramIsReplacedOnlyWhenNobodyNeedsIt(t *testing.T) {
	f := newLoopFixture(t, "", 0, nil)
	open := func(key string) (*loopSession, *loopServer) {
		s := &loopSession{key: key, principal: "p", st: loopState{Key: key, Principal: "p"}}
		srv, err := f.loops.serverForLogin(t.Context(), s, "codex", false, &loopSetup{})
		if err != nil {
			t.Fatal(err)
		}
		return s, srv
	}
	other, first := open("other")
	mine, shared := open("mine")
	if shared != first {
		t.Fatal("two conversations of one sign-in run two programs")
	}
	// The turn of mine is refused for its sign-in while the turn of other still runs.
	mine.server, mine.holdsSlot = first, true
	mine.st.ActiveTurn, mine.st.Inputs = "turn", map[string]*loopInput{}
	f.loops.logins = nil
	f.loops.finishTurn(mine, ports.AgentEvent{Kind: ports.AgentTurnCompleted, TurnID: "turn", Status: "failed", ErrorKind: ports.ErrorKindAuthLost})
	mine, fresh := open("mine")
	if fresh == first || first.srv.(guardedServer).isClosed() {
		t.Fatal("the next turn waits for the program with the refused sign-in, or the program ended under another conversation")
	}
	if _, again := open("third"); again != fresh {
		t.Fatal("a third conversation does not share the new program")
	}
	f.loops.mu.Lock()
	steered := other.slotOn
	f.loops.mu.Unlock()
	if srv, err := f.loops.serverForLogin(t.Context(), other, "codex", false, &loopSetup{}); err != nil || srv != steered || srv != first {
		t.Fatal("a message to the running turn went to another program")
	}
	other.holdsSlot = true
	f.loops.dropSlot(other)
	if !first.srv.(guardedServer).isClosed() || fresh.srv.(guardedServer).isClosed() || mine.server != fresh {
		t.Fatal("the last turn on the old program did not end it")
	}
}

// A login without a payment waits for its owner: the live turn ends with the cause and starts nothing.
func TestLiveConversationStartsNothingOnALoginWithoutAPayment(t *testing.T) {
	f := newLiveLoginFixture(t)
	f.setLogin(t, f.def.ID, false, nil)
	f.setLogin(t, liveLoginB, true, &providerlogins.Health{State: providerlogins.StateNeedsBilling})
	f.send(t, loopArgs("s1", "c1", 1, "d1"))
	eventually(t, "c1 is reported", func() bool { return f.reports.last("c1").Status == loopv1.StatusUndelivered })
	if got, bins := f.reports.last("c1").Reason, f.launcher.binaries(); got != "provider_logins_exhausted:needs_billing" || len(bins) != 0 {
		t.Fatalf("c1 ended with %q on servers %v, want provider_logins_exhausted:needs_billing and none started", got, bins)
	}
}

// threadOf is the thread srv runs a turn in.
func threadOf(srv *fakeAgentServer) string {
	srv.mu.Lock()
	defer srv.mu.Unlock()
	for thread := range srv.active {
		return thread
	}
	return ""
}

// IMPL-087 live r6, D-192 item 13: the first login in the owner's order is ready again after its limit. The next turn of the live conversation
// comes back to it, in a new thread with the recap, as a turn of Work would.
func TestLiveConversationComesBackToTheFirstReadyLoginWithTheRecap(t *testing.T) {
	f := newLiveLoginFixture(t)
	f.send(t, loopArgs("s1", "c1", 1, "d1"))
	eventually(t, "c1 delivered", func() bool { return f.status("c1") == loopv1.StatusDelivered })
	markActed(f, "c1")
	failTurn(f.launcher.last(), "thread-1", ports.ErrorKindRateLimit)
	eventually(t, "c1 unknown", func() bool { return f.status("c1") == loopv1.StatusOutcomeUnknown })
	f.send(t, loopArgs("s1", "c2", 2, "d1"))
	eventually(t, "c2 delivered", func() bool { return f.status("c2") == loopv1.StatusDelivered })
	f.launcher.last().finish("thread-1", "")
	eventually(t, "c2 done", func() bool { return f.status("c2") == loopv1.StatusDone })
	eventually(t, "the count ends", func() bool { return f.reg.Active(liveLoginB) == 0 })
	f.setLogin(t, f.def.ID, true, &providerlogins.Health{State: providerlogins.StateReady})
	f.send(t, loopArgs("s1", "c3", 3, "d1"))
	eventually(t, "c3 delivered", func() bool { return f.status("c3") == loopv1.StatusDelivered })
	recap, at := f.startedWith("c3")
	if !recap || at < 0 || at == 1 {
		t.Fatalf("c3 started on server %d with the recap %v, want a new thread with the recap away from codex-work", at, recap)
	}
	s := f.loops.sessions["s1"]
	s.mu.Lock()
	login := s.st.LoginID
	s.mu.Unlock()
	if login != "" {
		t.Fatalf("the conversation runs on %q, want the default login again", login)
	}
}

// markActed records that the turn of input id started a tool call, as the loop does when the agent calls one.
func markActed(f *liveLoginFixture, id string) {
	s := f.loops.sessions["s1"]
	s.mu.Lock()
	s.st.Inputs[id].Stages.FirstActMS = 5
	s.mu.Unlock()
}

// admittedTwice returns an operation of a command for which the barrier was asked a second window: Messenger refuses such a write as a
// conflict, so the live retry must never ask for one (IMPL-087 r2). "" when there is none.
func admittedTwice(b *fakeBarrier) string {
	b.muWrite.Lock()
	defer b.muWrite.Unlock()
	seen := map[string]bool{}
	for _, w := range b.writes {
		if w.Outcome != "" {
			continue
		}
		key := w.CommandID + "/" + w.Operation
		if seen[key] {
			return key
		}
		seen[key] = true
	}
	return ""
}

// A limit that refuses a live turn before any action carries the turn to the next login whole (IMPL-087 r2): the protected writes of
// thread/start, turn/start and turn/steer are transport, so the first input and the input steered into the turn are given again on the next
// login's own server, in a new thread, with no second barrier window (each operation goes out again under a basis check), and nothing ends
// as unknown.
func TestLiveRefusalBeforeAnyActionCarriesTheTurnToTheNextLogin(t *testing.T) {
	f := newLiveLoginFixture(t)
	f.send(t, loopArgs("s1", "c1", 1, "d1"))
	eventually(t, "c1 delivered", func() bool { return f.status("c1") == loopv1.StatusDelivered })
	f.send(t, loopArgs("s1", "c2", 2, "d1"))
	eventually(t, "c2 steered", func() bool { return f.status("c2") == loopv1.StatusSteered })
	first := f.launcher.last()
	checks := func() int { f.link.muWrite.Lock(); defer f.link.muWrite.Unlock(); return len(f.link.basisChecks) }
	before := checks()
	failTurn(first, "thread-1", ports.ErrorKindRateLimit)
	eventually(t, "the turn runs on codex-work", func() bool {
		bins := f.launcher.binaries()
		return len(bins) == 2 && bins[1] == "/bin/codex-work" && f.launcher.last().turnCount() == 1
	})
	second := f.launcher.last()
	eventually(t, "c2 joins the new turn", func() bool { return second.input("c2").ClientMessageID == "c2" })
	if got := second.input("c1"); got.ClientMessageID != "c1" {
		t.Fatalf("the first input did not reach the next login: %+v", got)
	}
	for _, id := range []string{"c1", "c2"} {
		if st := f.status(id); st == loopv1.StatusOutcomeUnknown || st == loopv1.StatusUndelivered {
			t.Fatalf("%s ended %q, want it carried to the next login", id, st)
		}
	}
	if key := admittedTwice(f.link); key != "" {
		t.Fatalf("the barrier was asked a second window for %s", key)
	}
	if checks() <= before {
		t.Fatal("the transport went out again without a basis check")
	}
	if st := f.reg.Snapshot().Health[f.def.ID].State; st != providerlogins.StateLimited {
		t.Fatalf("default login health = %q after the refusal, want limited", st)
	}
	second.finish("thread-1", "")
	eventually(t, "c1 done", func() bool { return f.status("c1") == loopv1.StatusDone })
}

// forbiddingLink refuses every action of the model as forbidden, as Messenger does for a key of a turn it does not know; a final text the host
// sends itself goes through.
type forbiddingLink struct {
	*fakeBarrier
}

func (l *forbiddingLink) Act(ctx context.Context, in loopv1.ActRequest) (loopv1.ActReceipt, error) {
	if !in.HostFinal {
		return loopv1.ActReceipt{}, wire.NewError(wire.CodeForbidden, "")
	}
	return l.fakeBarrier.Act(ctx, in)
}

// messengerLink is the link with the rule of Messenger: an action is applied only under the thread and turn of the last report of its first
// input that named a turn, as Orchestrator relays them (conversations.loopCommands); any other key is refused as forbidden.
type messengerLink struct {
	*fakeBarrier
	reports  *loopReports
	refuseMu sync.Mutex
	refused  int
}

func (l *messengerLink) Act(ctx context.Context, in loopv1.ActRequest) (loopv1.ActReceipt, error) {
	known := ""
	l.reports.mu.Lock()
	if len(in.CommandIDs) > 0 {
		for _, r := range l.reports.by[in.CommandIDs[0]] {
			if r.TurnID != "" {
				known = r.ThreadID + ":" + r.TurnID + ":"
			}
		}
	}
	l.reports.mu.Unlock()
	if known == "" || !strings.HasPrefix(in.ActionKey, known) {
		l.refuseMu.Lock()
		l.refused++
		l.refuseMu.Unlock()
		return loopv1.ActReceipt{}, wire.NewError(wire.CodeForbidden, "")
	}
	return l.fakeBarrier.Act(ctx, in)
}

// IMPL-087 live r3/r4: a turn carried to the next login runs on a new app-server process with a thread and a turn of its own. Its say reached
// Messenger while it knew only the thread and turn of the refused attempt and was refused as forbidden: the host never reported the new turn,
// since the input was delivered before and after the carry. The carried turn reports its new thread and turn, and its say is published.
func TestLiveCarriedTurnPublishesItsSayUnderItsNewTurn(t *testing.T) {
	f := newLiveLoginFixture(t)
	f.launcher.distinct = true
	link := &messengerLink{fakeBarrier: f.link, reports: f.reports}
	f.loops.cfg.Link = link
	f.send(t, loopArgs("s1", "c1", 1, "d1"))
	eventually(t, "c1 delivered", func() bool { return f.status("c1") == loopv1.StatusDelivered })
	eventually(t, "c1 delivered is reported", func() bool { return f.reports.last("c1").TurnID == "p1-turn-1" })
	failTurn(f.launcher.last(), "p1-thread-1", ports.ErrorKindProviderNetwork)
	eventually(t, "the turn runs on codex-work", func() bool {
		bins := f.launcher.binaries()
		return len(bins) == 2 && f.launcher.last().turnCount() == 1
	})
	second := f.launcher.last()
	second.mu.Lock()
	turn := second.active["p2-thread-1"]
	second.mu.Unlock()
	if turn == "" {
		t.Fatal("the carried turn has no thread of its own on the next server")
	}
	res := second.tools(context.Background(), ports.ToolCall{ThreadID: "p2-thread-1", TurnID: turn, CallID: "call-1", Tool: loopv1.ToolSay, Arguments: json.RawMessage(`{"text":"42"}`)})
	if !res.Success {
		t.Fatalf("the say of the carried turn = %+v after %d refusals; reports %+v", res, link.refused, f.reports.by["c1"])
	}
	second.finish("p2-thread-1", "")
	eventually(t, "c1 done", func() bool { return f.status("c1") == loopv1.StatusDone })
}

// IMPL-087 live r3: a say the server refused definitely is no visible action, and a turn that showed the person nothing else does not end as
// a silent success: its input ends with the cause, which the chat shows under the message with what to do.
func TestASayTheServerRefusesEndsTheTurnWithItsCause(t *testing.T) {
	f := newLoopFixture(t, "", 0, nil)
	link := &forbiddingLink{fakeBarrier: f.link}
	f.loops.cfg.Link = link
	f.send(t, loopArgs("s1", "c1", 1, "d1"))
	eventually(t, "delivered", func() bool { return f.status("c1") == loopv1.StatusDelivered })
	srv := f.launcher.last()
	res := srv.tools(context.Background(), ports.ToolCall{ThreadID: "thread-1", TurnID: "turn-1", CallID: "call-1", Tool: loopv1.ToolSay, Arguments: json.RawMessage(`{"text":"x"}`)})
	if res.Success || !strings.Contains(res.Text, "refused") {
		t.Fatalf("the refused say reads %+v to the model, want a refusal", res)
	}
	srv.finish("thread-1", "")
	eventually(t, "c1 ended", func() bool { return f.status("c1") == loopv1.StatusOutcomeUnknown })
	if got := f.reports.last("c1").Reason; got != loopv1.ReasonReplyRefused {
		t.Fatalf("c1 ended with reason %q, want %q", got, loopv1.ReasonReplyRefused)
	}
}

// A turn that started a tool call before the limit is never carried: a second run could repeat it. Its inputs end as before.
func TestLiveRefusalAfterAToolCallKeepsTheTurn(t *testing.T) {
	f := newLiveLoginFixture(t)
	f.send(t, loopArgs("s1", "c1", 1, "d1"))
	eventually(t, "c1 delivered", func() bool { return f.status("c1") == loopv1.StatusDelivered })
	markActed(f, "c1")
	failTurn(f.launcher.last(), "thread-1", ports.ErrorKindRateLimit)
	eventually(t, "c1 unknown", func() bool { return f.status("c1") == loopv1.StatusOutcomeUnknown })
	if n := len(f.launcher.binaries()); n != 1 {
		t.Fatalf("%d servers launched, want the turn kept on its login", n)
	}
}

// A lost sign-in that ends a live turn needs the owner's sign-in on that login.
func TestLiveAuthLostMakesTheLoginNeedSignIn(t *testing.T) {
	f := newLiveLoginFixture(t)
	f.send(t, loopArgs("s1", "c1", 1, "d1"))
	eventually(t, "c1 delivered", func() bool { return f.status("c1") == loopv1.StatusDelivered })
	markActed(f, "c1")
	failTurn(f.launcher.last(), "thread-1", ports.ErrorKindAuthLost)
	eventually(t, "c1 unknown", func() bool { return f.status("c1") == loopv1.StatusOutcomeUnknown })
	if st := f.reg.Snapshot().Health[f.def.ID].State; st != providerlogins.StateNeedsLogin {
		t.Fatalf("default login health = %q, want needs_login", st)
	}
}

// The history of a thread is read through the login its state names: none names the default login with its old key, a login that is gone
// or at another generation is refused, so the recovery ends in turn_lost.
func TestServerLoginOfAStateIsTheLoginItNames(t *testing.T) {
	f := newLiveLoginFixture(t)
	s := &loopSession{key: "s1", st: loopState{}}
	login, own, err := f.loops.serverLogin(s, "codex", true)
	if err != nil || own || login.ID != f.def.ID {
		t.Fatalf("a state without a login: %+v, own %t, %v; want the default login with the old paths", login, own, err)
	}
	s.st.LoginID, s.st.LoginGeneration = liveLoginB, 1
	if login, own, err = f.loops.serverLogin(s, "codex", true); err != nil || !own || login.ID != liveLoginB {
		t.Fatalf("a state on codex-work: %+v, own %t, %v", login, own, err)
	}
	if key := serverKeyOf("codex\x00p", login, own); key == "codex\x00p" {
		t.Fatalf("a login's own server has the key of the default one: %q", key)
	}
	s.st.LoginGeneration = 2
	if _, _, err = f.loops.serverLogin(s, "codex", true); !errors.Is(err, errLiveLoginGone) {
		t.Fatalf("a state at another generation: %v, want the login gone", err)
	}
	s.st.LoginID, s.st.LoginGeneration = "cccccccccccccccccccccccccccccccc", 1
	if _, _, err = f.loops.serverLogin(s, "codex", true); !errors.Is(err, errLiveLoginGone) {
		t.Fatalf("a state on a login the registry lacks: %v, want the login gone", err)
	}
}

// IMPL-087 live r5: the owner's order is a login without a sign-in, a switched-off login and a login whose sign-in expired. The turn leaves the
// first, skips the switched-off one and fails on the third; the closed circle ends the input with the typed cause the person reads, never an
// empty one, and the report names no login the turns run on.
func TestLiveClosedCircleWithASwitchedOffLoginInTheMiddleEndsWithItsCause(t *testing.T) {
	f := newLiveLoginsFixture(t, true)
	if err := f.reg.Update(func(r *providerlogins.Registry) error {
		for i := range r.Logins {
			if r.Logins[i].ID == liveLoginB {
				r.Logins[i].Enabled = false
			}
		}
		r.Revision++
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	f.send(t, loopArgs("s1", "c1", 1, "d1"))
	eventually(t, "c1 delivered", func() bool { return f.status("c1") == loopv1.StatusDelivered })
	failTurn(f.launcher.last(), "thread-1", ports.ErrorKindAuthLost)
	eventually(t, "the turn runs on codex-work-2", func() bool {
		bins := f.launcher.binaries()
		return len(bins) == 2 && f.launcher.last().turnCount() == 1
	})
	if bins := f.launcher.binaries(); bins[1] != "/bin/codex-work-2" {
		t.Fatalf("the turn went to %s past the switched-off login, want codex-work-2", bins[1])
	}
	failTurn(f.launcher.last(), "thread-1", ports.ErrorKindAuthLost)
	// The turn did nothing on any login, so its input ends undelivered, not unknown (IMPL-087 R4-06).
	eventually(t, "c1 ends", func() bool { return f.status("c1") == loopv1.StatusUndelivered })
	if got := f.reports.last("c1").Reason; got != "provider_logins_exhausted:needs_login" {
		t.Fatalf("the closed circle ended the input with %q, want provider_logins_exhausted:needs_login", got)
	}
	for _, ex := range f.reg.Report() {
		if ex.Current != "" {
			t.Fatalf("no login can run turns, yet the report names %s as current", ex.Current)
		}
	}
}

// IMPL-087 live r5: the login whose turn completed last is current only while turns can start on it; switched off, it is not.
func TestReportNamesNoCurrentLoginTheTurnsCannotRunOn(t *testing.T) {
	f := newLiveLoginFixture(t)
	setLogins := func(enabled bool) {
		if err := f.reg.Update(func(r *providerlogins.Registry) error {
			r.LastSucceeded["codex"] = liveLoginB
			for i := range r.Logins {
				if r.Logins[i].ID == liveLoginB {
					r.Logins[i].Enabled = enabled
				}
			}
			r.Revision++
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	current := func() string {
		for _, ex := range f.reg.Report() {
			if ex.Executor == "codex" {
				return ex.Current
			}
		}
		return ""
	}
	setLogins(true)
	if got := current(); got != liveLoginB {
		t.Fatalf("current = %q, want the login whose turn completed last", got)
	}
	setLogins(false)
	if got := current(); got != "" {
		t.Fatalf("current = %q after the owner switched it off, want none", got)
	}
}

// A live turn refused before any action goes round the circle of its conversation (IMPL-087 r3 N02): the turn goes A → B → C and never back to
// A while C can run it; when the circle closes, its inputs end with the typed cause, not a bare failure. Each login the turn left on a missed
// answer is marked failing (D-192 item 13, IMPL-087 live r3), so the window shows it as not answering.
func TestLiveRefusalsGoRoundTheCircleOfTheConversation(t *testing.T) {
	f := newLiveLoginsFixture(t, true)
	f.send(t, loopArgs("s1", "c1", 1, "d1"))
	eventually(t, "c1 delivered", func() bool { return f.status("c1") == loopv1.StatusDelivered })
	failTurn(f.launcher.last(), "thread-1", ports.ErrorKindProviderNetwork)
	eventually(t, "the turn runs on codex-work", func() bool {
		bins := f.launcher.binaries()
		return len(bins) == 2 && bins[1] == "/bin/codex-work" && f.launcher.last().turnCount() == 1
	})
	failTurn(f.launcher.last(), "thread-1", ports.ErrorKindProviderNetwork)
	eventually(t, "the turn runs on codex-work-2", func() bool {
		bins := f.launcher.binaries()
		return len(bins) == 3 && f.launcher.last().turnCount() == 1
	})
	if bins := f.launcher.binaries(); bins[2] != "/bin/codex-work-2" {
		t.Fatalf("after A and B the turn went to %s, want codex-work-2 (servers %v)", bins[2], bins)
	}
	// The login the turn left on one missed answer is marked: the window shows it as not answering.
	if h := f.reg.Snapshot().Health[f.def.ID]; h.State != providerlogins.StateFailing || f.reg.Routes().Usable(f.def.ID, f.def.Generation, time.Now()) {
		t.Fatalf("the login the turn left is not marked failing: %+v", h)
	}
	failTurn(f.launcher.last(), "thread-1", ports.ErrorKindProviderNetwork)
	// The closed circle did nothing: the input ends undelivered with the usage the turn measured, so the next strict input is not held and
	// the quota hold is returned (IMPL-087 R4-06).
	eventually(t, "c1 ends", func() bool { return f.status("c1") == loopv1.StatusUndelivered })
	eventually(t, "c1 is reported with its usage", func() bool {
		r := f.reports.last("c1")
		return r.Status == loopv1.StatusUndelivered && r.Usage != nil
	})
	if reason := f.reports.last("c1").Reason; !strings.HasPrefix(reason, orch.CodeLoginsExhausted) && !strings.HasPrefix(reason, ports.ProviderLimitCode+":") {
		t.Fatalf("the closed circle ended the input with %q, want its typed cause", reason)
	}
	if bins := f.launcher.binaries(); len(bins) != 3 {
		t.Fatalf("a closed circle started another server: %v", bins)
	}
	if c := f.reg.Routes().Circle(liveCircleJob("s1"), "codex"); len(c.Visited) != 0 {
		t.Fatalf("the circle of an ended turn is kept: %+v", c)
	}
}
