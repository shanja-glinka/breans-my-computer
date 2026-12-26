package hostworker

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/loopv1"
)

// keptCLI is a CLI that keeps each thread in a file of its directory, as the real ones do: a new process knows the threads whose files are
// still there.
type keptCLI struct {
	dir string

	mu        sync.Mutex
	servers   []*keptServer
	resumeErr error
	version   string
}

type keptServer struct {
	guardedServer
	cli *keptCLI
}

func (c *keptCLI) Launch(_ context.Context, spec ports.AgentServerSpec) (ports.AgentServer, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	fake := newFakeAgentServer()
	fake.prefix, fake.tools = "0123456789-kept-", spec.ToolCalls
	for _, s := range c.servers {
		fake.threads = append(fake.threads, make([]string, len(s.threads)-len(fake.threads))...)
	}
	s := &keptServer{guardedServer: guardedServer{fake}, cli: c}
	c.servers = append(c.servers, s)
	return s, nil
}

func (s *keptServer) file(id string) string { return filepath.Join(s.cli.dir, "rollout-"+id+".jsonl") }

func (s *keptServer) StartThread(ctx context.Context, spec ports.ThreadSpec) (string, error) {
	id, err := s.guardedServer.StartThread(ctx, spec)
	if err == nil {
		err = os.WriteFile(s.file(id), []byte("history"), 0o600)
	}
	return id, err
}

func (s *keptServer) ResumeThread(ctx context.Context, id string, _ ports.ThreadSpec) error {
	if err := fakeGuardedWrite(ctx, loopv1.WriteThreadResume); err != nil {
		return err
	}
	s.cli.mu.Lock()
	failure := s.cli.resumeErr
	s.cli.mu.Unlock()
	s.mu.Lock()
	s.log("resume:" + id)
	s.mu.Unlock()
	if failure != nil {
		return failure
	}
	if _, err := os.Stat(s.file(id)); err != nil {
		return ports.ErrThreadNotFound
	}
	return nil
}

// Version is the login of a unit bound to it.
func (c *keptCLI) Version(context.Context, string) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.version, nil
}

func (c *keptCLI) last() *keptServer {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.servers) == 0 {
		return nil
	}
	return c.servers[len(c.servers)-1]
}

func (c *keptCLI) files(t *testing.T) []string {
	t.Helper()
	entries, err := os.ReadDir(c.dir)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range entries {
		out = append(out, strings.TrimSuffix(strings.TrimPrefix(e.Name(), "rollout-"), ".jsonl"))
	}
	return out
}

// keptHost runs the loops of a system host over the CLI; the root outlives a restart.
type keptHost struct {
	*loopFixture
	cli *keptCLI
}

func newKeptHost(t *testing.T, root string, cli *keptCLI, tune func(*AssistantLoopsConfig)) *keptHost {
	t.Helper()
	f := newLoopFixtureWith(t, root, 0, nil, func(cfg *AssistantLoopsConfig) {
		perSessionServers(20 * time.Millisecond)(cfg)
		cfg.Launcher = cli
		cfg.ThreadRoots = func(ThreadRef) []string { return []string{cli.dir} }
		cfg.LoginVersion = func(context.Context, string) (string, error) {
			cli.mu.Lock()
			defer cli.mu.Unlock()
			return cli.version, nil
		}
		if tune != nil {
			tune(cfg)
		}
	})
	return &keptHost{loopFixture: f, cli: cli}
}

// say gives one input and ends its turn; it returns the process that ran it and the text the agent read.
func (h *keptHost) say(t *testing.T, args loopv1.InputArgs) (srv *keptServer, thread, text string) {
	t.Helper()
	sendProtectedClaim(t, h.loops, args, loopv1.CommandInputTools)
	id := args.HostCommandID
	eventually(t, id+" delivered", func() bool { return h.status(id) == loopv1.StatusDelivered })
	srv, thread = h.cli.last(), h.reports.last(id).ThreadID
	text = srv.input(args.Input.CommandID).Text
	srv.finish(thread, "done")
	eventually(t, id+" done", func() bool { return h.status(id) == loopv1.StatusDone })
	return srv, thread, text
}

func keptInput(t *testing.T, seq int64) loopv1.InputArgs {
	t.Helper()
	name := string(rune('a' + seq - 1))
	a := protectedClaim(t, "inbox-"+name, 6+seq)
	a.Input.Seq, a.Input.CommandID, a.Input.Text, a.Input.Bootstrap = seq, "message-"+name, "words "+name, "recap of the conversation"
	return a
}

func keptDir(t *testing.T) *keptCLI {
	t.Helper()
	return &keptCLI{dir: t.TempDir(), version: "login-1"}
}

// After the process closed, and after a restart of the host, the person goes on in the same thread: no recap, only what changed.
func TestConversationGoesOnInItsThreadAfterTheProcessClosedAndTheHostRestarted(t *testing.T) {
	root, cli := t.TempDir(), keptDir(t)
	h := newKeptHost(t, root, cli, nil)
	first, thread, text := h.say(t, keptInput(t, 1))
	if !strings.Contains(text, "recap of the conversation") {
		t.Fatalf("the first input opened its thread without the recap: %q", text)
	}
	eventually(t, "the idle process is closed", first.isClosed)

	b := keptInput(t, 2)
	b.Input.Since = []loopv1.SinceNote{{At: time.Now().Add(-time.Hour), Text: "an old note"}, {At: time.Now().Add(time.Second), Text: "a new note"}}
	time.Sleep(20 * time.Millisecond)
	second, same, text := h.say(t, b)
	if second == first || same != thread || strings.Contains(text, "recap") || strings.Contains(text, "an old note") ||
		!strings.Contains(text, "a new note") || !strings.HasSuffix(text, "words b") {
		t.Fatalf("thread %s then %s, text %q", thread, same, text)
	}
	if used := h.reports.last(b.HostCommandID).Usage; used == nil || used.InputTokens != 0 {
		t.Fatalf("the tokens of the thread before the pause were charged again: %+v", used)
	}
	h.cancel()
	_ = h.loops.Close()

	h = newKeptHost(t, root, cli, nil)
	third, same, text := h.say(t, keptInput(t, 3))
	if third == second || same != thread || strings.Contains(text, "recap") {
		t.Fatalf("after a restart thread %s then %s, text %q", thread, same, text)
	}
	if calls := third.history(); !slices.Contains(calls, "resume:"+thread) || slices.ContainsFunc(calls, func(c string) bool { return strings.HasPrefix(c, "start_thread") }) {
		t.Fatalf("calls %q", calls)
	}
}

// Whatever the thread rests on that changed ends it: the next input opens a new thread with the recap and the old files go.
func TestAChangedBasisOpensANewThreadAndRemovesTheOldFiles(t *testing.T) {
	for name, change := range map[string]func(h *keptHost, a *loopv1.InputArgs){
		"a message was deleted": func(_ *keptHost, a *loopv1.InputArgs) { a.Input.Erased = 1 },
		"the settings changed":  func(_ *keptHost, a *loopv1.InputArgs) { a.Manifest = toolsManifest("another prompt", "codex") },
		"another login":         func(h *keptHost, _ *loopv1.InputArgs) { h.cli.mu.Lock(); h.cli.version = "login-2"; h.cli.mu.Unlock() },
		"the thread cannot load": func(h *keptHost, _ *loopv1.InputArgs) {
			h.cli.mu.Lock()
			h.cli.resumeErr = errors.New("damaged")
			h.cli.mu.Unlock()
		},
		"its files are gone": func(h *keptHost, _ *loopv1.InputArgs) { _ = os.RemoveAll(h.cli.dir); _ = os.Mkdir(h.cli.dir, 0o700) },
	} {
		t.Run(name, func(t *testing.T) {
			h := newKeptHost(t, "", keptDir(t), nil)
			first, thread, _ := h.say(t, keptInput(t, 1))
			eventually(t, "the idle process is closed", first.isClosed)
			b := keptInput(t, 2)
			change(h, &b)
			second, other, text := h.say(t, b)
			if other == thread || !strings.Contains(text, "recap of the conversation") || second.turnCount() != 1 {
				t.Fatalf("thread %s then %s, turns %d, text %q", thread, other, second.turnCount(), text)
			}
			eventually(t, "only the new thread is kept", func() bool { return slices.Equal(h.cli.files(t), []string{other}) })
		})
	}
}

// The first turn after a load that fails before it did anything is given to a new thread, and the person gets one answer.
func TestAFailedFirstTurnOfAKeptThreadGoesToANewOne(t *testing.T) {
	h := newKeptHost(t, "", keptDir(t), nil)
	first, thread, _ := h.say(t, keptInput(t, 1))
	eventually(t, "the idle process is closed", first.isClosed)
	b := keptInput(t, 2)
	sendProtectedClaim(t, h.loops, b, loopv1.CommandInputTools)
	eventually(t, "B delivered into the kept thread", func() bool { return h.reports.last(b.HostCommandID).ThreadID == thread })
	broken := h.cli.last()
	broken.mu.Lock()
	turn := broken.active[thread]
	broken.mu.Unlock()
	broken.events <- ports.AgentEvent{Kind: ports.AgentTurnCompleted, ThreadID: thread, TurnID: turn, Status: "failed"}
	eventually(t, "B delivered into a new thread", func() bool {
		r := h.reports.last(b.HostCommandID)
		return r.Status == loopv1.StatusDelivered && r.ThreadID != thread
	})
	if next := h.cli.last(); next == broken || !strings.Contains(next.input(b.Input.CommandID).Text, "recap of the conversation") {
		t.Fatal("the input did not reach a new process with the recap")
	}
}

// reactionInput is a turn between two messages: its tools differ from those of the talk, so it has a thread of its own.
func reactionInput(t *testing.T, seq int64) loopv1.InputArgs {
	t.Helper()
	a := keptInput(t, seq)
	a.Input.Kind, a.Manifest = loopv1.KindReaction, toolsManifest("prompt of a reaction", "codex")
	return a
}

// A reaction, a planned run or a picture between two messages costs the talk nothing: the next message goes on in the thread of the talk, with
// what was said meanwhile, in the same process, in a new one and after a restart. Only the thread of the talk is kept.
func TestTheTalkGoesOnInItsThreadAfterARunOfAnotherKind(t *testing.T) {
	for name, idle := range map[string]time.Duration{"a process for each": 20 * time.Millisecond, "one process": time.Hour, "a unit that runs one thread": time.Hour} {
		t.Run(name, func(t *testing.T) {
			root, cli := t.TempDir(), keptDir(t)
			unit := name == "a unit that runs one thread"
			start := func() *keptHost {
				return newKeptHost(t, root, cli, func(cfg *AssistantLoopsConfig) {
					cfg.ProtectedIdle = idle
					if unit {
						cfg.Backends = map[string]AssistantBackend{loopExecutorCodex: {Launcher: cli, SessionServer: cfg.SessionServer, Versions: cli}}
					}
				})
			}
			h := start()
			foreign := keptInput(t, 1)
			foreign.Input.Foreign = true
			first, talk, _ := h.say(t, foreign)
			if idle < time.Hour {
				eventually(t, "the idle process is closed", first.isClosed)
			}
			if _, other, text := h.say(t, reactionInput(t, 2)); other == talk || !strings.Contains(text, "recap of the conversation") {
				t.Fatalf("the reaction ran in the thread of the talk: %s, %q", other, text)
			}
			b := keptInput(t, 3)
			b.Input.Since = []loopv1.SinceNote{{At: time.Now().Add(-time.Hour), Text: "message [1] me: old"}, {At: time.Now().Add(time.Second), Text: "message [9] me: the morning report"}}
			_, same, text := h.say(t, b)
			if same != talk || strings.Contains(text, "recap") || strings.Contains(text, "me: old") || !strings.Contains(text, "the morning report") || !strings.HasSuffix(text, "words c") {
				t.Fatalf("thread %s then %s, text %q", talk, same, text)
			}
			s := h.loops.sessionSnapshot()[0]
			s.mu.Lock()
			own := s.st.OwnWordsThread
			s.mu.Unlock()
			if own != "" {
				t.Fatal("the thread forgot that it read another person's words")
			}
			eventually(t, "only the thread of the talk is kept", func() bool { return slices.Equal(cli.files(t), []string{talk}) })

			h.say(t, reactionInput(t, 4))
			h.cancel()
			_ = h.loops.Close()
			h = start()
			if _, same, text := h.say(t, keptInput(t, 5)); same != talk || strings.Contains(text, "recap") {
				t.Fatalf("after a restart thread %s then %s, text %q", talk, same, text)
			}
			// Changed settings end the talk's thread too: nothing waits for a talk that cannot come back.
			h.say(t, reactionInput(t, 6))
			changed := keptInput(t, 7)
			changed.Manifest = toolsManifest("another prompt", "codex")
			_, other, _ := h.say(t, changed)
			eventually(t, "only the new thread is kept", func() bool { return other != talk && slices.Equal(cli.files(t), []string{other}) })
			for i, s := range cli.servers {
				loads := slices.DeleteFunc(s.history(), func(c string) bool { return !strings.HasPrefix(c, "start_thread") && !strings.HasPrefix(c, "resume:") })
				if unit && len(loads) != 1 {
					t.Fatalf("unit %d was asked for %d threads: %q", i, len(loads), loads)
				}
			}
		})
	}
}

// What the owner erased is not kept in the thread that waits either.
func TestForgetRemovesTheThreadThatWaitsForTheTalk(t *testing.T) {
	h := newKeptHost(t, "", keptDir(t), nil)
	h.say(t, keptInput(t, 1))
	h.say(t, reactionInput(t, 2))
	eventually(t, "both threads are kept", func() bool { return len(h.cli.files(t)) == 2 })
	h.loops.forget(loopv1.InterruptArgs{SessionKey: "s1", Forget: &loopv1.ForgetThread{Below: 1}})
	eventually(t, "both are gone", func() bool { return len(h.cli.files(t)) == 0 })
}

// The order of the owner's erasure reaches the host before any new message: the thread goes with its process and files.
func TestForgetRemovesTheThreadWithoutANewMessage(t *testing.T) {
	h := newKeptHost(t, "", keptDir(t), func(cfg *AssistantLoopsConfig) { cfg.ProtectedIdle = time.Hour })
	srv, _, _ := h.say(t, keptInput(t, 1))
	router := CommandRouter{Loops: h.loops}
	order := func(below string) {
		router.Handle(t.Context(), ports.HostCommand{ID: "forget-" + below, Kind: loopv1.CommandInterrupt, PrincipalID: "p", Args: []byte(`{"sessionKey":"s1","commandId":"","reason":"erased","forget":{"below":` + below + `}}`)}, func(ports.HostCommandUpdate) {})
	}
	order("0")
	time.Sleep(2 * loopTick)
	if len(h.cli.files(t)) != 1 || srv.isClosed() {
		t.Fatal("a thread of the current mark was dropped")
	}
	order("1")
	eventually(t, "the thread is gone", func() bool { return len(h.cli.files(t)) == 0 && srv.isClosed() })
}

// Threads past the term go, and past the space the oldest go first; the conversation in use and the files of others stay.
func TestSweepKeepsTheHostWithinItsTermAndSpace(t *testing.T) {
	now := time.Now()
	dir := t.TempDir()
	file := func(id string, size int, age time.Duration) {
		path := filepath.Join(dir, "rollout-"+id+".jsonl")
		if err := os.WriteFile(path, make([]byte, size), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(path, now.Add(-age), now.Add(-age)); err != nil {
			t.Fatal(err)
		}
	}
	l := NewAssistantLoops(AssistantLoopsConfig{
		Root: t.TempDir(), ThreadRoots: func(ThreadRef) []string { return []string{dir} }, ThreadBytes: 250, Now: func() time.Time { return now }, Log: slog.New(slog.DiscardHandler),
	})
	day := 24 * time.Hour
	add := func(key, id string, age time.Duration, active string) *loopSession {
		file(id, 100, age)
		return l.session(key, loopState{Key: key, Principal: "p", ThreadID: id, LastTurn: now.Add(-age), ActiveTurn: active})
	}
	expired := add("s1", "thread-0000000000001", 8*day, "")
	oldest := add("s2", "thread-0000000000002", 5*day, "")
	busy := add("s3", "thread-0000000000003", 6*day, "turn")
	recent := add("s4", "thread-0000000000004", day, "")
	file("thread-0000000000005", 100, 9*day)
	expired.st.Aside = &asideThread{ThreadID: "thread-0000000000005", LastTurn: now.Add(-9 * day)}
	file("thread-of-nobody-0001", 10, 9*day)
	file("thread-of-nobody-0002", 10, time.Minute)
	l.sweepThreads(t.Context())
	for s, want := range map[*loopSession]bool{expired: true, oldest: true, busy: false, recent: false} {
		if (len(s.expire) > 0) != want {
			t.Errorf("%s: chosen %v, want %v", s.key, s.expire, want)
		}
	}
	if len(expired.expire) != 2 {
		t.Errorf("a session with two threads past the term gives up %v", expired.expire)
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 6 || slices.ContainsFunc(entries, func(e os.DirEntry) bool { return strings.Contains(e.Name(), "nobody-0001") }) {
		t.Fatalf("files left: %v", entries)
	}
}

// A removal takes the files of that thread only.
func TestRemoveThreadTouchesNoOtherThread(t *testing.T) {
	dir := t.TempDir()
	day := filepath.Join(dir, "2026", "12", "24")
	if err := os.MkdirAll(filepath.Join(day, "thread-0000000000001"), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"rollout-thread-0000000000001.jsonl", "rollout-thread-0000000000002.jsonl", "thread-0000000000001/tool.txt"} {
		if err := os.WriteFile(filepath.Join(day, name), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	l := NewAssistantLoops(AssistantLoopsConfig{Root: t.TempDir(), ServerPerSession: true, ThreadRoots: func(ThreadRef) []string { return []string{dir, filepath.Join(dir, "missing")} }, Log: slog.New(slog.DiscardHandler)})
	for _, id := range []string{"", "thread", "../thread-0000000000002", "thread-0000000000001"} {
		if err := l.removeThread(t.Context(), ThreadRef{Executor: "codex"}, id); err != nil {
			t.Fatal(err)
		}
	}
	entries, _ := os.ReadDir(day)
	if len(entries) != 1 || entries[0].Name() != "rollout-thread-0000000000002.jsonl" {
		t.Fatalf("left %v", entries)
	}
}

func TestKeptClaudeHandsSweepLeavesTheAdjacentHumanJournal(t *testing.T) {
	dir := t.TempDir()
	id := "11111111-2222-4333-8444-555555555555"
	own := filepath.Join(dir, id+".jsonl")
	human := filepath.Join(dir, id+"-human.jsonl")
	then := time.Now().Add(-10 * 24 * time.Hour)
	for _, path := range []string{own, human} {
		if err := os.WriteFile(path, []byte("journal"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(path, then, then); err != nil {
			t.Fatal(err)
		}
	}
	l, s, _, _ := handsFixture(t)
	l.cfg.ThreadRoots = func(ThreadRef) []string {
		t.Fatal("the home project directory must not be enumerated")
		return nil
	}
	l.cfg.ThreadFiles = func(_ ThreadRef, got string) []string {
		if got != id {
			t.Fatalf("unexpected thread %q", got)
		}
		return []string{own, filepath.Join(dir, id)}
	}
	s.principal, s.st.ThreadID, s.st.LastTurn = "owner", id, then
	s.st.ActiveTurn, s.st.Inputs = "", nil
	l.sweepThreads(t.Context())
	l.dropUnwanted(s)
	l.removeDropped(t.Context(), s)
	if _, err := os.Stat(own); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("swept assistant journal: %v", err)
	}
	if data, err := os.ReadFile(human); err != nil || string(data) != "journal" {
		t.Fatalf("adjacent human journal = %q, %v", data, err)
	}
}
