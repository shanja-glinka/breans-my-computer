package hostworker

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/providerlogins"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	ws1 "github.com/shanja-glinka/agent-threads/services/main/internal/wire/worksessionv1"
)

// IMPL-087 sessions v1, findings of the code review (Sol, 10 Dec 2026).

// A refusal stays unreported until the Orchestrator answers that it stored it: a report lost on the way stops nothing, the refusal survives
// a restart of the host, and only the answer naming the same refusal lets the pane stop (R6).
func TestRefusedPaneWaitsForTheOrchestratorsRecord(t *testing.T) {
	s := slOpen(t, slProfiles{slDir(slBroken): slProfile(t, false)})
	key := "a1b2c3d4e5f6a7d1"
	if reason := s.m.start(t.Context(), "laptop-claude", slArgs(key)); reason != "" {
		t.Fatalf("start refused: %s", reason)
	}
	k := s.m.key(key)
	s.m.refuse(k, "login_refused:needs_login", nil)
	// No answer came: the pane is not stopped (the runtime here cannot even read the pane, so a stop attempt would fail the test).
	s.m.stopRefusedPane(t.Context(), k)
	if s.m.key(key) == nil {
		t.Fatal("the pane stopped before the Orchestrator stored its refusal")
	}
	again, err := NewWorkSessions(s.m.cfg, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	if rk := again.key(key); rk == nil || rk.Refused != "login_refused:needs_login" || rk.RefusedReported {
		t.Fatalf("after a restart the pane is %+v, want its refusal kept and unreported", rk)
	}
	s.m.frame(t.Context(), ws1.Frame{Type: ws1.FrameRefusalsRecorded, Sessions: []ws1.LiveSession{{Key: key, LoginRefused: "login_refused:needs_billing"}}})
	if k.RefusedReported {
		t.Fatal("an answer naming another refusal marked this one reported")
	}
	s.m.frame(t.Context(), ws1.Frame{Type: ws1.FrameRefusalsRecorded, Sessions: []ws1.LiveSession{{Key: key, LoginRefused: "login_refused:needs_login"}}})
	if !k.RefusedReported {
		t.Fatal("the Orchestrator's answer did not mark the refusal reported")
	}
}

// listJournals is a Codex journal reader whose rollouts are the ids given, each found by its folder and time alone.
type listJournals struct {
	ports.SessionJournals
	ids []string
}

func (listJournals) Dir(string) string { return "sessions" }

func (j listJournals) Discover(_, _, _ string, _ time.Time, taken map[string]bool) (nativeID, path string) {
	for _, id := range j.ids {
		if !taken[id] {
			return id, "/rollouts/" + id + ".jsonl"
		}
	}
	return "", ""
}

// A Codex rollout is the pane's own only as the one candidate no other pane of the same folders can claim; otherwise it is read as before
// IMPL-087, but the binding stays unknown, no turn proves the login, and the watcher of terminal refusals does not read it (R3, round 4).
func TestCodexRolloutOfAnotherPaneProvesNothing(t *testing.T) {
	cases := []struct {
		name  string
		ids   []string
		rival bool
		owned bool
	}{
		{"two candidates", []string{"r1", "r2"}, false, false},
		{"a rival pane in the same folders", []string{"r1"}, true, false},
		{"the one candidate", []string{"r1"}, false, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			m, err := NewWorkSessions(WorkSessionsConfig{
				Runtime: &specRuntime{}, Launcher: &slLauncher{}, Link: nilLink{}, Root: t.TempDir(), InputTimeout: time.Minute, QuestionGrace: time.Second,
				Journals: listJournals{ids: tc.ids},
			}, slog.New(slog.DiscardHandler))
			if err != nil {
				t.Fatal(err)
			}
			started := time.Now().UnixMilli()
			m.mu.Lock()
			m.keys["a1b2c3d4e5f6a7d2"] = &keyState{Key: "a1b2c3d4e5f6a7d2", Executor: executorCodex, LoginID: slWork, LoginGeneration: 1, Dir: "/work", JournalRoot: "/codex/sessions", Started: started}
			if tc.rival {
				m.keys["a1b2c3d4e5f6a7d3"] = &keyState{Key: "a1b2c3d4e5f6a7d3", Executor: executorCodex, Dir: "/work", JournalRoot: "/codex/sessions", Started: started}
			}
			m.mu.Unlock()
			if got := m.nativeID("a1b2c3d4e5f6a7d2"); got != "r1" {
				t.Fatalf("native id %q, want r1 as before IMPL-087", got)
			}
			k := m.key("a1b2c3d4e5f6a7d2")
			if k.NativeOwned != tc.owned || m.ownsNative(k.Key) != tc.owned {
				t.Fatalf("owned = %v, want %v", k.NativeOwned, tc.owned)
			}
			live := ws1.LiveSession{Key: k.Key, NativeID: "r1"}
			k.BindingProven = k.NativeOwned
			m.withLogin(&live)
			if (live.LoginID != "") != tc.owned {
				t.Fatalf("reported login %q, owned %v", live.LoginID, tc.owned)
			}
			if !tc.owned {
				m.cfg.Logins = slSessionLogins{}
				m.watchTerminalRefusals()
				m.mu.Lock()
				_, watched := m.watch[k.Key]
				m.mu.Unlock()
				if watched {
					t.Fatal("the watcher of terminal refusals reads a rollout that is not the pane's own")
				}
			}
		})
	}
}

// slSessionLogins is a SessionLogins with nothing behind it: only the calls a test reaches exist.
type slSessionLogins struct{ SessionLogins }

// A pane on the default login whose CLI wrote no journal ends the message with its own cause and stops, without any confirmation to wait
// for; a command login in the same case waits for the owner's confirmation (R2).
func TestPaneWithoutJournalEndsWithItsCause(t *testing.T) {
	for _, command := range []bool{false, true} {
		s := slOpen(t, slProfiles{slDir(slBroken): slProfile(t, false)})
		if !command {
			plDisable(t, s.reg, "op-off", "claude", slBroken, slWork)
		}
		s.m.cfg.Journals = fakeFindJournals{}
		key := "a1b2c3d4e5f6a7d4"
		if reason := s.m.start(t.Context(), "laptop-claude", slArgs(key)); reason != "" {
			t.Fatalf("start refused: %s", reason)
		}
		k := s.m.key(key)
		in := &hostInput{CommandID: "cmd-j", Args: ws1.InputArgs{Key: key, Executor: "claude", Text: "hi"}, Status: ws1.InputTyped, Typed: time.Now().Add(-2 * profileGrace)}
		s.m.inputs[in.CommandID] = in
		if !s.m.profileUnproven(in) {
			t.Fatalf("command=%v: the missing journal was not noticed", command)
		}
		want, state := "login_refused:default_journal_missing", s.reg.Snapshot().Health[s.def].State
		if command {
			want, state = "login_refused:journal_missing", s.reg.Snapshot().Health[slBroken].State
			if state != providerlogins.StateNeedsConfirm {
				t.Fatalf("the command login is %s, want needs_confirm", state)
			}
		} else if state == providerlogins.StateNeedsConfirm {
			t.Fatal("the default login waits for a confirmation")
		}
		if in.Status != ws1.InputUndelivered || in.Reason != want || k.Refused != want {
			t.Fatalf("command=%v: input %s %s, pane refused %q; want %s", command, in.Status, in.Reason, k.Refused, want)
		}
	}
}

// failingRelease is a registry seam whose file does not take a trial release while fail is set.
type failingRelease struct {
	SessionLogins
	fail *bool
}

func (f failingRelease) ReleaseTrial(route LoginRoute) (bool, error) {
	if *f.fail {
		return false, errors.New("disk full")
	}
	return f.SessionLogins.ReleaseTrial(route)
}

// A trial release the registry file did not take is kept and written at a later tick, also after the pane is gone (R4).
func TestTrialReleaseIsTriedAgainUntilWritten(t *testing.T) {
	s := slOpen(t, slProfiles{slDir(slWork): slProfile(t, false)})
	plDisable(t, s.reg, "op-off", "claude", slBroken)
	key := "a1b2c3d4e5f6a7d5"
	if reason := s.m.start(t.Context(), "laptop-claude", slArgs(key)); reason != "" {
		t.Fatalf("start refused: %s", reason)
	}
	k := s.m.key(key)
	fail := true
	s.m.cfg.Logins = failingRelease{SessionLogins: s.reg.SessionRoutes(), fail: &fail}
	s.m.releaseKeyTrial(k)
	if h := s.reg.Snapshot().Health[slWork]; !h.TrialReserved || len(s.m.releases) != 1 {
		t.Fatalf("health %+v, kept releases %d; want the trial held and its release kept", h, len(s.m.releases))
	}
	fail = false
	s.m.retryReleases()
	if h := s.reg.Snapshot().Health[slWork]; h.TrialReserved || len(s.m.releases) != 0 {
		t.Fatalf("health %+v, kept releases %d; want the trial released", h, len(s.m.releases))
	}
}

// The probe of a login is kept by its generation: a login confirmed again with another program is probed again, and its snapshot is
// compared with its own digest before any probe runs it (R1).
func TestStartProbeIsKeptByGeneration(t *testing.T) {
	s := slOpen(t, slProfiles{slDir(slWork): slProfile(t, false)})
	c := s.m.newStartChoice(context.Background(), "claude")
	l, _ := s.reg.Login(slWork)
	if !c.runs(l) || s.probes.Load() != 1 {
		t.Fatalf("first probe: probes %d", s.probes.Load())
	}
	next := l
	next.Generation, next.Binding.SHA256 = 2, strings.Repeat("ee", 32)
	if c.runs(next) {
		t.Fatal("the next generation ran on the probe of the earlier one")
	}
	if n := s.probes.Load(); n != 1 {
		t.Fatalf("probes = %d: the changed snapshot was probed", n)
	}
	// The snapshot of the login chosen changes after its probe: the profile probe does not run it.
	if err := os.WriteFile(s.reg.SnapshotPath(l), []byte("#!/bin/sh\necho replaced\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, _, reason := c.prepare(LoginRoute{Login: l}); reason != reasonUnverified {
		t.Fatalf("prepare of the snapshot changed after its probe: %q", reason)
	}
}

// The native id a report learns is read under the same lock by the watcher and the report of the login (R3; run with -race).
func TestNativeIDIsReadUnderTheLock(t *testing.T) {
	m, err := NewWorkSessions(WorkSessionsConfig{
		Runtime: &specRuntime{}, Launcher: &slLauncher{}, Link: nilLink{}, Root: t.TempDir(), InputTimeout: time.Minute, QuestionGrace: time.Second,
		Journals: listJournals{ids: []string{"r1"}},
	}, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	m.cfg.Logins = slSessionLogins{}
	key := "a1b2c3d4e5f6a7d6"
	m.mu.Lock()
	m.keys[key] = &keyState{Key: key, Executor: executorCodex, LoginID: slWork, LoginGeneration: 1, Dir: "/work", JournalRoot: "/codex/sessions", Started: time.Now().UnixMilli()}
	m.mu.Unlock()
	done := make(chan struct{})
	go func() {
		defer close(done)
		m.nativeID(key)
	}()
	for range 50 {
		live := ws1.LiveSession{Key: key}
		m.withLogin(&live)
		m.ownsNative(key)
	}
	<-done
	if !m.ownsNative(key) {
		t.Fatal("the one rollout of the pane is not its own")
	}
}

// The same text typed by hand into a neighbouring pane proves no rollout: two panes of the same folders on provider logins each read a
// rollout as before IMPL-087, and neither owns it, whatever the messages of the conversation (Sol code review R3, round 4).
func TestTextTypedByHandProvesNoRollout(t *testing.T) {
	m, err := NewWorkSessions(WorkSessionsConfig{
		Runtime: &specRuntime{}, Launcher: &slLauncher{}, Link: nilLink{}, Root: t.TempDir(), InputTimeout: time.Minute, QuestionGrace: time.Second,
		Journals: listJournals{ids: []string{"rollout-b", "rollout-a"}},
	}, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	a, b := "a1b2c3d4e5f6a7da", "a1b2c3d4e5f6a7db"
	started := time.Now().UnixMilli()
	m.mu.Lock()
	for _, key := range []string{a, b} {
		m.keys[key] = &keyState{Key: key, Executor: executorCodex, LoginID: slWork, LoginGeneration: 1, Dir: "/work", JournalRoot: "/codex/sessions", Started: started}
	}
	// The conversation typed «status» into B; the person typed the same into A by hand, which no input records.
	m.inputs["in-b"] = &hostInput{CommandID: "in-b", Args: ws1.InputArgs{Key: b, Text: "status"}, Status: ws1.InputTyped, Typed: time.Now()}
	m.mu.Unlock()
	na, nb := m.nativeID(a), m.nativeID(b)
	if na == "" || nb == "" || na == nb {
		t.Fatalf("native ids %q, %q; want two distinct rollouts read as before", na, nb)
	}
	if m.ownsNative(a) || m.ownsNative(b) {
		t.Fatal("a rollout became a pane's own by the text of a message")
	}
}

// The start's sweep of lost trials the registry file did not take is tried again with the panes remembered then (code review R4, round 2).
func TestSweepOfLostTrialsIsTriedAgain(t *testing.T) {
	s := slOpen(t, slProfiles{slDir(slWork): slProfile(t, false)})
	err := s.reg.Update(func(r *providerlogins.Registry) error {
		r.Health[slBroken] = providerlogins.Health{Generation: 1, State: providerlogins.StateUnchecked, TrialReserved: true, TrialOwner: "ws:lost:x"}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	fail := true
	logins := failingSweep{SessionLogins: s.reg.SessionRoutes(), fail: &fail}
	s.m.UseLogins(logins, s.m.cfg.LoginExecutor, s.m.cfg.LoginSnapshot, s.m.cfg.LoginProfiles)
	if h := s.reg.Snapshot().Health[slBroken]; !h.TrialReserved || !s.m.sweepPending {
		t.Fatalf("health %+v, pending %v; want the sweep kept", h, s.m.sweepPending)
	}
	fail = false
	s.m.retryReleases()
	if h := s.reg.Snapshot().Health[slBroken]; h.TrialReserved || s.m.sweepPending {
		t.Fatalf("health %+v, pending %v; want the lost trial released", h, s.m.sweepPending)
	}
}

// failingSweep is a registry seam whose file does not take a sweep while fail is set.
type failingSweep struct {
	SessionLogins
	fail *bool
}

func (f failingSweep) ReleaseTrialsExcept(prefix string, keep map[string]bool) error {
	if *f.fail {
		return errors.New("disk full")
	}
	return f.SessionLogins.ReleaseTrialsExcept(prefix, keep)
}

// Without the Orchestrator's announcement that it answers stored refusals a new pane chooses no provider login and starts as before
// IMPL-087 sessions v1; a refusal of a pane that runs on a login never counts as reported by being sent, only by the stored answer (code
// review R6, round 4).
func TestLoginsWaitForTheAnnouncedAnswer(t *testing.T) {
	s := slOpen(t, slProfiles{slDir(slBroken): slProfile(t, false)})
	// A new link: its Orchestrator has not announced the answer (an older one never will).
	s.m.mu.Lock()
	s.m.refusalAcks = false
	s.m.mu.Unlock()
	old := "a1b2c3d4e5f6a7dc"
	if reason := s.m.start(t.Context(), "laptop-claude", slArgs(old)); reason != "" {
		t.Fatalf("start refused: %s", reason)
	}
	if k := s.m.key(old); k == nil || k.LoginID != "" || k.TrialOwner != "" || (s.launcher.as != nil && s.launcher.as.CLI != "") {
		t.Fatalf("a pane chose a login without the announcement: %+v, launched as %+v", k, s.launcher.as)
	}
	s.m.frame(t.Context(), ws1.Frame{Type: ws1.FrameRefusalsRecorded})
	key := "a1b2c3d4e5f6a7dd"
	if reason := s.m.start(t.Context(), "laptop-claude", slArgs(key)); reason != "" {
		t.Fatalf("start refused: %s", reason)
	}
	k := s.m.key(key)
	if k == nil || k.LoginID == "" {
		t.Fatalf("after the announcement the pane runs on no login: %+v", k)
	}
	s.m.refuse(k, "login_refused:needs_login", nil)
	// The link drops and a new one opens to an Orchestrator that never answers: however long it stays silent, the refusal is not reported
	// and the pane does not stop (the runtime here cannot even read the pane, so a stop attempt would fail the test).
	s.m.mu.Lock()
	s.m.refusalAcks = false
	s.m.mu.Unlock()
	s.m.stopRefusedPane(t.Context(), k)
	if k.RefusedReported || s.m.key(key) == nil {
		t.Fatal("the refused pane stopped without the Orchestrator's answer")
	}
}

// The sweep of lost trials never releases the trial of a start between its choice of a login and the record of its pane: it waits for the
// next tick, and releases the trial then only when no pane holds it (code review R4, round 4).
func TestSweepSparesTheTrialOfAStartInFlight(t *testing.T) {
	s := slOpen(t, slProfiles{slDir(slWork): slProfile(t, false)})
	plDisable(t, s.reg, "op-off", "claude", slBroken)
	logins := s.m.cfg.Logins
	// A start chose its login: its trial is taken, the pane is not remembered yet.
	s.m.trials.RLock()
	route, ok := logins.SelectFor("claude", "ws:new:x", "", func(providerlogins.Login) bool { return true }, time.Now())
	if !ok || route.Owner == "" {
		s.m.trials.RUnlock()
		t.Fatalf("no trial chosen: %+v", route)
	}
	s.m.mu.Lock()
	s.m.sweepPending = true
	s.m.mu.Unlock()
	done := make(chan struct{})
	go func() {
		defer close(done)
		s.m.retryReleases()
	}()
	<-done
	if h := s.reg.Snapshot().Health[route.Login.ID]; !h.TrialReserved || !s.m.sweepPending {
		s.m.trials.RUnlock()
		t.Fatalf("health %+v, pending %v; the sweep released the trial of a start in flight", h, s.m.sweepPending)
	}
	// The start is remembered with that trial; the sweep runs at the next tick and keeps it.
	s.m.mu.Lock()
	s.m.keys["a1b2c3d4e5f6a7de"] = &keyState{Key: "a1b2c3d4e5f6a7de", Executor: executorClaude, LoginID: route.Login.ID, LoginGeneration: route.Login.Generation, TrialOwner: route.Owner}
	s.m.mu.Unlock()
	s.m.trials.RUnlock()
	s.m.retryReleases()
	if h := s.reg.Snapshot().Health[route.Login.ID]; !h.TrialReserved || s.m.sweepPending {
		t.Fatalf("health %+v, pending %v; want the sweep done and the remembered trial kept", h, s.m.sweepPending)
	}
}

// A Codex pane started before the announcement, without a login, only guessed its rollout: the guess is no proof, so a pane of a provider
// login in the same folders proves no rollout its own while that one may still be its — neither the rollout the guess left over nor the
// guessed one (code review R3, round 5).
func TestCodexGuessOfAPaneWithoutLoginProvesNothing(t *testing.T) {
	m, err := NewWorkSessions(WorkSessionsConfig{
		Runtime: &specRuntime{}, Launcher: &slLauncher{}, Link: nilLink{}, Root: t.TempDir(), InputTimeout: time.Minute, QuestionGrace: time.Second,
		Journals: listJournals{ids: []string{"r1", "r2"}},
	}, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	started := time.Now().UnixMilli()
	m.mu.Lock()
	// The older pane guessed r1, the rollout of the v1 pane; r2 is its own.
	m.keys["a1b2c3d4e5f6a7e3"] = &keyState{Key: "a1b2c3d4e5f6a7e3", Executor: executorCodex, NativeID: "r1", Dir: "/work", JournalRoot: "/codex/sessions", Started: started}
	m.keys["a1b2c3d4e5f6a7e2"] = &keyState{Key: "a1b2c3d4e5f6a7e2", Executor: executorCodex, LoginID: slWork, LoginGeneration: 1, Dir: "/work", JournalRoot: "/codex/sessions", Started: started}
	m.mu.Unlock()
	if got := m.nativeID("a1b2c3d4e5f6a7e2"); got != "r2" {
		t.Fatalf("native id %q, want r2, the one the guess left, as before IMPL-087", got)
	}
	k := m.key("a1b2c3d4e5f6a7e2")
	if k.NativeOwned || m.ownsNative(k.Key) {
		t.Fatal("the pane of a provider login took the rollout the older pane's guess left as its own")
	}
}

// announceConn is a link whose Orchestrator announces that it answers stored refusals and then holds the link open until closed.
type announceConn struct {
	announced bool
	closed    chan struct{}
}

func (c *announceConn) Read(ctx context.Context) (ws1.Frame, error) {
	if !c.announced {
		c.announced = true
		return ws1.Frame{Type: ws1.FrameRefusalsRecorded}, nil
	}
	select {
	case <-c.closed:
		return ws1.Frame{}, errors.New("link closed")
	case <-ctx.Done():
		return ws1.Frame{}, ctx.Err()
	}
}

func (*announceConn) Write(context.Context, ws1.Frame) error { return nil }
func (*announceConn) Close(string) error                     { return nil }

// The announcement belongs to its link: after the link closes, a start accepted meanwhile (the HTTP command poll runs on its own) chooses
// no provider login until the next link announces again (code review R6, round 5).
func TestLoginsEndWithTheAnnouncingLink(t *testing.T) {
	s := slOpen(t, slProfiles{slDir(slBroken): slProfile(t, false)})
	s.m.mu.Lock()
	s.m.out, s.m.refusalAcks = nil, false
	s.m.mu.Unlock()
	if s.m.cfg.Report <= 0 {
		s.m.cfg.Report = time.Hour
	}
	conn := &announceConn{closed: make(chan struct{})}
	done := make(chan struct{})
	go func() {
		defer close(done)
		s.m.serve(t.Context(), conn)
	}()
	deadline := time.Now().Add(5 * time.Second)
	for !s.m.loginsOn(slArgs("a1b2c3d4e5f6a7e4")) {
		if time.Now().After(deadline) {
			t.Fatal("the open link's announcement did not turn provider logins on")
		}
		time.Sleep(5 * time.Millisecond)
	}
	close(conn.closed)
	<-done
	s.m.mu.Lock()
	acks := s.m.refusalAcks
	s.m.mu.Unlock()
	if acks || s.m.loginsOn(slArgs("a1b2c3d4e5f6a7e4")) {
		t.Fatal("the announcement of a closed link still turns provider logins on")
	}
	key := "a1b2c3d4e5f6a7e4"
	if reason := s.m.start(t.Context(), "laptop-claude", slArgs(key)); reason != "" {
		t.Fatalf("start refused: %s", reason)
	}
	if k := s.m.key(key); k == nil || k.LoginID != "" || k.TrialOwner != "" {
		t.Fatalf("a start between links chose a login: %+v", k)
	}
	// An announcement with no open link (a frame of a link already gone) turns nothing on either.
	s.m.frame(t.Context(), ws1.Frame{Type: ws1.FrameRefusalsRecorded})
	if s.m.loginsOn(slArgs(key)) {
		t.Fatal("provider logins are on without an open link")
	}
}
