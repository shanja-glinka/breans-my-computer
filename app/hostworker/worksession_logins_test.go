package hostworker

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	orch "github.com/shanja-glinka/agent-threads/services/main/internal/domain/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/providerlogins"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	ws1 "github.com/shanja-glinka/agent-threads/services/main/internal/wire/worksessionv1"
)

// IMPL-087 sessions v1: the interactive sessions of the computer on its provider logins.

const (
	slBroken = "cccccccccccccccccccccccccccccccc" // claude-work-9, first in the owner's order
	slWork   = "dddddddddddddddddddddddddddddddd" // claude-work-2, second
)

// slLauncher records the account a pane was launched on.
type slLauncher struct {
	as       *ports.LaunchAccount
	launches int
}

func (l *slLauncher) Launch(args ws1.StartArgs, dir, home, journal string) (ports.InteractiveLaunch, error) {
	return l.LaunchAs(args, dir, home, journal, ports.LaunchAccount{})
}

func (l *slLauncher) LaunchAs(args ws1.StartArgs, _, _, _ string, as ports.LaunchAccount) (ports.InteractiveLaunch, error) {
	l.launches++
	l.as = &as
	cli := as.CLI
	if cli == "" {
		cli = "/usr/local/bin/claude-work-2"
	}
	argv := []string{cli}
	if args.ResumeNativeID != "" {
		argv = append(argv, "--resume", args.ResumeNativeID)
	}
	return ports.InteractiveLaunch{Argv: argv}, nil
}

func (l *slLauncher) PrivateFiles(string) []string { return nil }

// slExec is the CLI executor of a command login: its probe reports the digest given, and counts its calls.
type slExec struct {
	ports.CLIExecutor
	digest string
	probes *atomic.Int32
}

func (e slExec) Probe(context.Context) (ports.Capabilities, error) {
	e.probes.Add(1)
	return ports.Capabilities{Executor: "claude", CLIVersion: "2.1.337", BinaryDigest: e.digest}, nil
}

// slProfiles answers the folders of each snapshot.
type slProfiles map[string]ports.LoginProfile

func (p slProfiles) Prove(_ context.Context, _, bin string, _ []string) (ports.LoginProfile, error) {
	if prof, ok := p[filepath.Base(filepath.Dir(bin))]; ok {
		return prof, nil
	}
	return ports.LoginProfile{}, ports.ErrProfileUnproven
}

// slSetup is a computer with claude-work-9 and claude-work-2 ahead of the default login, their snapshots on disk, and sessions on them.
type slSetup struct {
	m        *WorkSessions
	reg      *LoginRegistry
	launcher *slLauncher
	runtime  *specRuntime
	probes   *atomic.Int32
	def      string
}

func slOpen(t *testing.T, profiles slProfiles) *slSetup {
	t.Helper()
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "state"), 0o700); err != nil {
		t.Fatal(err)
	}
	reg := plOpen(t, filepath.Join(root, "state"), "claude")
	def := reg.Logins("claude")[0].ID
	snapshot := func(l providerlogins.Login) string { return reg.SnapshotPath(l) }
	digests := map[string]string{}
	err := reg.Update(func(r *providerlogins.Registry) error {
		var logins []providerlogins.Login
		for _, id := range []string{slBroken, slWork} {
			label := map[string]string{slBroken: "claude-work-9", slWork: "claude-work-2"}[id]
			l := providerlogins.Login{
				ID: id, Executor: "claude", Kind: providerlogins.KindCommand, Label: label, Generation: 1, Enabled: true,
				Binding: providerlogins.Binding{InvokedPath: "/Users/owner/.local/bin/" + label},
			}
			path := snapshot(l)
			if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
				return err
			}
			body := []byte("#!/bin/sh\n# " + label + "\n")
			if err := os.WriteFile(path, body, 0o700); err != nil {
				return err
			}
			sum := sha256.Sum256(body)
			l.Binding.SHA256 = hex.EncodeToString(sum[:]) // bare hex, as the registry keeps it
			digests[id] = "sha256:" + l.Binding.SHA256    // the probe's form
			logins = append(logins, l)
		}
		r.Logins = append(logins, r.Logins...)
		// The priority among unchecked logins is meaningful only without a ready default.
		r.Health[def] = providerlogins.Health{Generation: 1, State: providerlogins.StateUnchecked}
		r.Revision++
		return nil
	})
	if err != nil {
		t.Fatalf("add logins: %v", err)
	}
	probes := &atomic.Int32{}
	launcher, runtime := &slLauncher{}, &specRuntime{}
	m, err := NewWorkSessions(WorkSessionsConfig{
		Runtime: runtime, Launcher: launcher, Link: nilLink{}, Root: filepath.Join(root, "ws"), OwnLogin: true, InputTimeout: time.Minute, QuestionGrace: time.Second,
		Env:        []string{"PATH=/bin", "HOME=/Users/owner"},
		Principals: []ports.PrincipalInfo{{ID: "laptop-claude", AuthMode: "cli_login", Executors: []string{"claude"}}},
	}, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	exec := func(l providerlogins.Login) (ports.CLIExecutor, bool) {
		return slExec{digest: digests[l.ID], probes: probes}, true
	}
	m.UseLogins(reg.SessionRoutes(), exec, snapshot, profiles)
	// The Orchestrator of the open link announced that it answers stored refusals: new panes choose provider logins (code review R6, rounds
	// 4 and 5). The link's frames are kept and not read.
	m.mu.Lock()
	m.out = make(chan ws1.Frame, 1024)
	m.mu.Unlock()
	m.frame(t.Context(), ws1.Frame{Type: ws1.FrameRefusalsRecorded})
	return &slSetup{m: m, reg: reg, launcher: launcher, runtime: runtime, probes: probes, def: def}
}

func slArgs(key string) ws1.StartArgs {
	return ws1.StartArgs{SessionID: "s-" + key, Key: key, Executor: "claude", Profile: orch.WorkProfileRead, NewNativeID: "11111111-2222-4333-8444-555555555555"}
}

func slProfile(t *testing.T, loggedOut bool) ports.LoginProfile {
	t.Helper()
	dir := t.TempDir()
	return ports.LoginProfile{ConfigDir: dir, JournalRoot: filepath.Join(dir, "projects"), LoggedOut: loggedOut}
}

// slDir is the snapshot directory name of login id at generation 1, the key slProfiles answers by.
func slDir(id string) string { return id + "-1" }

// claude-work-9 first in the order and signed out: its CLI says so before the pane starts, the login is marked needs_login, its trial is
// released, and the pane starts on claude-work-2 under its own snapshot and in the Claude folder its CLI named (D-192 item 13, Sol r4 M1).
func TestSessionStartSkipsASignedOutLoginToTheNextReady(t *testing.T) {
	work := slProfile(t, false)
	s := slOpen(t, slProfiles{slDir(slBroken): slProfile(t, true), slDir(slWork): work})
	if reason := s.m.start(t.Context(), "laptop-claude", slArgs("a1b2c3d4e5f6a7b1")); reason != "" {
		t.Fatalf("start refused: %s", reason)
	}
	snap := s.reg.Snapshot()
	if h := snap.Health[slBroken]; h.State != providerlogins.StateNeedsLogin || h.TrialReserved {
		t.Fatalf("claude-work-9 health = %+v, want needs_login with no trial", h)
	}
	workLogin, _ := s.reg.Login(slWork)
	if s.launcher.as == nil || s.launcher.as.CLI != s.reg.SnapshotPath(workLogin) || s.launcher.as.ClaudeConfigDir != work.ConfigDir {
		t.Fatalf("launched on %+v, want the snapshot of claude-work-2 in its own folder", s.launcher.as)
	}
	if !strings.HasSuffix(s.runtime.spec.Argv[0], "/claude-work-2") {
		t.Fatalf("argv[0] = %s, want the snapshot under the name claude-work-2", s.runtime.spec.Argv[0])
	}
	k := s.m.key("a1b2c3d4e5f6a7b1")
	if k == nil || k.LoginID != slWork || k.LoginGeneration != 1 || k.JournalRoot != work.JournalRoot || !k.CommandLogin {
		t.Fatalf("key state = %+v, want the pane on claude-work-2", k)
	}
	if h := snap.Health[slWork]; !h.TrialReserved || h.TrialOwner != k.TrialOwner || !strings.HasPrefix(h.TrialOwner, "ws:") {
		t.Fatalf("claude-work-2 trial = %+v, want it held by the pane (%s)", h, k.TrialOwner)
	}
	if sw := snap.LastSwitch["claude"]; sw.From != slBroken || sw.To != slWork || sw.Reason != providerlogins.ReasonNeedsLogin {
		t.Fatalf("last switch = %+v, want claude-work-9 → claude-work-2 for needs_login", sw)
	}
}

// A snapshot whose content changed since it was added is refused before its CLI is probed or run (Sol r4 B1), the start goes on to the
// next login, and the digest kept as bare hex matches the probe's sha256: form.
func TestSessionStartChecksTheSnapshotDigestBeforeItsProbe(t *testing.T) {
	s := slOpen(t, slProfiles{slDir(slBroken): slProfile(t, false), slDir(slWork): slProfile(t, false)})
	broken, _ := s.reg.Login(slBroken)
	if err := os.WriteFile(s.reg.SnapshotPath(broken), []byte("#!/bin/sh\necho replaced\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	if reason := s.m.start(t.Context(), "laptop-claude", slArgs("a1b2c3d4e5f6a7b2")); reason != "" {
		t.Fatalf("start refused: %s", reason)
	}
	if k := s.m.key("a1b2c3d4e5f6a7b2"); k == nil || k.LoginID != slWork {
		t.Fatalf("key state = %+v, want the pane on claude-work-2", k)
	}
	if n := s.probes.Load(); n != 1 {
		t.Fatalf("probes = %d, want only claude-work-2 probed", n)
	}
}

// A command login whose folders are not proven never starts a pane and never gets a consent: with no other login enabled the start is
// refused with the technical cause, not as switched off (Sol r4 M1, M4).
func TestSessionStartRefusesUnprovenFoldersWithTheirCause(t *testing.T) {
	s := slOpen(t, slProfiles{})
	plDisable(t, s.reg, "op-off", "claude", s.def)
	reason := s.m.start(t.Context(), "laptop-claude", slArgs("a1b2c3d4e5f6a7b3"))
	if reason != reasonProfileUnproven || s.launcher.launches != 0 {
		t.Fatalf("reason %q, launches %d; want %s with nothing launched", reason, s.launcher.launches, reasonProfileUnproven)
	}
	for id, h := range s.reg.Snapshot().Health {
		if h.TrialReserved {
			t.Fatalf("login %s keeps a trial after a refused start: %+v", id, h)
		}
	}
}

// Every login at its limit: the start does not run into it, and its reason names the earliest reset (Sol r4 M4).
func TestSessionStartNamesTheLimitWhenEveryLoginWaitsForIt(t *testing.T) {
	s := slOpen(t, slProfiles{slDir(slBroken): slProfile(t, false), slDir(slWork): slProfile(t, false)})
	until := time.Now().Add(time.Hour).UTC().Truncate(time.Second)
	routes := s.reg.SessionRoutes()
	for i, id := range []string{slBroken, slWork, s.def} {
		l, _ := s.reg.Login(id)
		if err := routes.Record(LoginRoute{Login: l}, "lim-"+id, providerlogins.Outcome{Kind: providerlogins.OutcomeLimited, Until: until.Add(time.Duration(i) * time.Minute)}, time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	reason := s.m.start(t.Context(), "laptop-claude", slArgs("a1b2c3d4e5f6a7b4"))
	if reason != "provider_limit:"+until.Format(time.RFC3339) || s.launcher.launches != 0 {
		t.Fatalf("reason %q, launches %d; want the earliest reset", reason, s.launcher.launches)
	}
}

// The trial of the second candidate of a start is held by the pane too (Sol r4 M3): a turn's unknown outcome does not release it, the
// pane's own release does.
func TestSessionTrialOfTheNextCandidateIsHeldByThePane(t *testing.T) {
	s := slOpen(t, slProfiles{slDir(slWork): slProfile(t, false)})
	if reason := s.m.start(t.Context(), "laptop-claude", slArgs("a1b2c3d4e5f6a7b5")); reason != "" {
		t.Fatalf("start refused: %s", reason)
	}
	k := s.m.key("a1b2c3d4e5f6a7b5")
	work, _ := s.reg.Login(slWork)
	s.reg.Routes().Report(LoginRoute{Login: work}, "turn-1", providerlogins.Outcome{Kind: providerlogins.OutcomeUnknown}, time.Now())
	if h := s.reg.Snapshot().Health[slWork]; !h.TrialReserved || h.TrialOwner != k.TrialOwner {
		t.Fatalf("after a turn's unknown outcome the trial is %+v, want it still the pane's", h)
	}
	s.m.releaseKeyTrial(k)
	if h := s.reg.Snapshot().Health[slWork]; h.TrialReserved {
		t.Fatalf("after the pane's release the trial is %+v", h)
	}
}

// A trial a crashed host chose and never recorded is released at the next start of the sessions; a remembered pane keeps its own.
func TestLostSessionTrialsAreReleasedOnStart(t *testing.T) {
	s := slOpen(t, slProfiles{slDir(slWork): slProfile(t, false)})
	err := s.reg.Update(func(r *providerlogins.Registry) error {
		r.Health[slBroken] = providerlogins.Health{Generation: 1, State: providerlogins.StateUnchecked, TrialReserved: true, TrialOwner: "ws:lost:x"}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	s.m.UseLogins(s.reg.SessionRoutes(), s.m.cfg.LoginExecutor, s.m.cfg.LoginSnapshot, s.m.cfg.LoginProfiles)
	if h := s.reg.Snapshot().Health[slBroken]; h.TrialReserved {
		t.Fatalf("lost trial kept: %+v", h)
	}
}

// A resume runs only on the login its native session ran on while it may run; a login that needs a sign-in since, or a start without the
// login of its native session, opens a new session instead (Sol r4 B4).
func TestSessionResumeOnlyOnItsUsableLogin(t *testing.T) {
	work := slProfile(t, false)
	native := "99999999-2222-4333-8444-555555555555"
	if err := os.MkdirAll(filepath.Join(work.JournalRoot, "-Users-owner"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(work.JournalRoot, "-Users-owner", native+".jsonl"), []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	s := slOpen(t, slProfiles{slDir(slWork): work})
	if err := s.reg.Update(func(r *providerlogins.Registry) error {
		r.Health[s.def] = providerlogins.Health{Generation: 1, State: providerlogins.StateReady}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	s.m.cfg.Journals = fakeFindJournals{}
	args := slArgs("a1b2c3d4e5f6a7b6")
	args.NewNativeID, args.ResumeNativeID, args.ResumeLoginID, args.ResumeLoginGeneration = "", native, slWork, 1
	if reason := s.m.start(t.Context(), "laptop-claude", args); reason != "" {
		t.Fatalf("resume refused: %s", reason)
	}
	k := s.m.key(args.Key)
	if k == nil || k.NativeID != native || k.LoginID != slWork || !k.BindingProven || k.Note != "" {
		t.Fatalf("key state = %+v, want the resume on claude-work-2", k)
	}

	// The same login signed out since: a new session on the next login, marked restarted.
	l, _ := s.reg.Login(slWork)
	if err := s.reg.SessionRoutes().Record(LoginRoute{Login: l}, "out", providerlogins.Outcome{Kind: providerlogins.OutcomeNeedsLogin}, time.Now()); err != nil {
		t.Fatal(err)
	}
	args.Key = "a1b2c3d4e5f6a7b7"
	if reason := s.m.start(t.Context(), "laptop-claude", args); reason != "" {
		t.Fatalf("fresh start refused: %s", reason)
	}
	if k := s.m.key(args.Key); k == nil || k.NativeID == native || k.Note != ws1.NoteRestarted || k.LoginID == slWork {
		t.Fatalf("key state = %+v, want a new session on another login", k)
	}

	// No login recorded with the native session: never resumed.
	args.Key, args.ResumeLoginID, args.ResumeLoginGeneration = "a1b2c3d4e5f6a7b8", "", 0
	if reason := s.m.start(t.Context(), "laptop-claude", args); reason != "" {
		t.Fatalf("start refused: %s", reason)
	}
	if k := s.m.key(args.Key); k == nil || k.NativeID == native || k.Note != ws1.NoteRestarted {
		t.Fatalf("key state = %+v, want a new session", k)
	}
	// A legacy computer signal can no longer choose any login.
	s.m.UseDevices(everyAccess{})
	args.Key, args.ConversationID, args.SignalOnly, args.Computer = "a1b2c3d4e5f6a7b9", "c1", true, true
	s.m.cfg.ComputerHome = t.TempDir()
	if reason := s.m.start(t.Context(), "laptop-claude", args); reason != "signal_session_denied" {
		t.Fatalf("signal start reason %q, want signal_session_denied", reason)
	}
}

// A refusal of the pane's login ends the message with its cause, marks the login, and stops typing into the pane; the report carries the
// login only once the native session is proven, and the refusal for the Orchestrator (Sol r4 R6).
func TestSessionRefusalMarksTheLoginAndEndsTheMessage(t *testing.T) {
	s := slOpen(t, slProfiles{slDir(slBroken): slProfile(t, false)})
	key := "a1b2c3d4e5f6a7c1"
	if reason := s.m.start(t.Context(), "laptop-claude", slArgs(key)); reason != "" {
		t.Fatalf("start refused: %s", reason)
	}
	k := s.m.key(key)
	live := ws1.LiveSession{Key: key, NativeID: k.NativeID}
	s.m.withLogin(&live)
	if live.LoginID != "" {
		t.Fatalf("report before proof names login %s", live.LoginID)
	}
	k.BindingProven = true
	in := &hostInput{CommandID: "cmd-1", Args: ws1.InputArgs{Key: key, Executor: "claude", Text: "say hi"}, Status: ws1.InputTyped, Typed: time.Now()}
	s.m.inputs[in.CommandID] = in
	s.m.beginLoginTurn(in, k)
	if n := s.reg.Active(slBroken); n != 1 {
		t.Fatalf("active turns on the login = %d, want 1", n)
	}
	s.m.refusedInput(in, providerlogins.RefusalNeedsLogin)
	if in.Status != ws1.InputUndelivered || in.Reason != "login_refused:needs_login" {
		t.Fatalf("input %s %s, want undelivered login_refused:needs_login", in.Status, in.Reason)
	}
	if h := s.reg.Snapshot().Health[slBroken]; h.State != providerlogins.StateNeedsLogin || h.TrialReserved {
		t.Fatalf("login health = %+v, want needs_login and the pane's trial released", h)
	}
	s.m.settleLoginTurn(in)
	if n := s.reg.Active(slBroken); n != 0 {
		t.Fatalf("active turns after the end = %d", n)
	}
	if h := s.reg.Snapshot().Health[slBroken]; h.State != providerlogins.StateNeedsLogin {
		t.Fatalf("the settle of the refused message changed the health: %+v", h)
	}
	live = ws1.LiveSession{Key: key, NativeID: k.NativeID}
	s.m.withLogin(&live)
	if live.LoginID != slBroken || live.LoginGeneration != 1 || live.LoginRefused != "login_refused:needs_login" {
		t.Fatalf("report = %+v, want the login and its refusal", live)
	}
	queued := &hostInput{CommandID: "cmd-2", Args: ws1.InputArgs{Key: key, Executor: "claude", Text: "again"}, Status: ws1.InputQueued, Created: time.Now()}
	s.m.advance(t.Context(), queued, orch.LiveWorkSession{Key: key, Alive: true}, true, nil, nil)
	if queued.Status != ws1.InputUndelivered || queued.Reason != "login_refused:needs_login" {
		t.Fatalf("queued input %s %s, want it ended before typing with the refusal", queued.Status, queued.Reason)
	}
}

// fakeFindJournals finds a Claude journal by its file under root, as the real reader does.
type fakeFindJournals struct{ ports.SessionJournals }

func (fakeFindJournals) Dir(string) string { return "projects" }

func (fakeFindJournals) Find(_, root, native string) (string, error) {
	matches, _ := filepath.Glob(filepath.Join(root, "*", native+".jsonl"))
	if len(matches) == 0 {
		return "", os.ErrNotExist
	}
	return matches[0], nil
}
