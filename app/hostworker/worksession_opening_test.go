package hostworker

import (
	"context"
	"path/filepath"
	"sync"
	"testing"
	"time"

	orch "github.com/shanja-glinka/agent-threads/services/main/internal/domain/orchestration"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	ws1 "github.com/shanja-glinka/agent-threads/services/main/internal/wire/worksessionv1"
)

// typedRuntime is a runtime whose prompt is ready and which records every typed message.
type typedRuntime struct {
	ports.WorkSessionRuntime
	mu    *sync.Mutex
	typed *[]string
}

func (r typedRuntime) List(context.Context) ([]orch.LiveWorkSession, error) { return nil, nil }
func (r typedRuntime) Readiness(context.Context, string) (ports.InputReadiness, error) {
	return ports.InputReady, nil
}

func (r typedRuntime) Type(_ context.Context, _ string, input []byte) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	*r.typed = append(*r.typed, string(input))
	return nil
}

func openingFixture(t *testing.T, opening bool, started time.Time) (sessions *WorkSessions, typed *[]string) {
	t.Helper()
	typed = &[]string{}
	m := sessionFixture(t, t.TempDir(), typedRuntime{mu: &sync.Mutex{}, typed: typed}, &sessionCredentials{home: t.TempDir()})
	m.remember(&keyState{Key: legacyKey, Executor: "codex", Started: started.UnixMilli(), Journal: true, Opening: opening},
		startArgs{args: ws1.StartArgs{SessionID: "s", Key: legacyKey, Executor: "codex", Profile: orch.WorkProfileRead}, principal: "h-codex"})
	return m, typed
}

func queuedInput() *hostInput {
	return &hostInput{CommandID: "c", Args: ws1.InputArgs{Key: legacyKey, Text: "hello"}, Status: ws1.InputQueued, Created: time.Now()}
}

// Stage, 1 Nov 2026: a renewed Codex session took its greeting and the chat message typed right after it as one prompt;
// the message was never answered as itself. It waits for the first prompt's turn instead.
func TestMessageWaitsForTheFirstPromptOfANewSession(t *testing.T) {
	t.Parallel()
	m, typed := openingFixture(t, true, time.Now())
	in := queuedInput()
	m.typeInput(t.Context(), in, map[string]time.Time{}, nil)
	if len(*typed) != 0 || in.Status != ws1.InputQueued {
		t.Fatalf("typed %q, status %s: a message must not join the unfinished first prompt", *typed, in.Status)
	}
}

// A first prompt that never finishes gives the message up before it is typed, so an ordinary chat turn answers it.
func TestMessageIsGivenUpUntypedWhenTheFirstPromptNeverFinishes(t *testing.T) {
	t.Parallel()
	m, typed := openingFixture(t, true, time.Now().Add(-openingGrace-time.Second))
	in := queuedInput()
	m.typeInput(t.Context(), in, map[string]time.Time{}, nil)
	if len(*typed) != 0 || in.Status != ws1.InputUndelivered || in.Reason != ReasonSessionNotReady {
		t.Fatalf("typed %q, status %s, reason %q: want given up untyped as %s", *typed, in.Status, in.Reason, ReasonSessionNotReady)
	}
}

// A session without a pending first prompt takes the message at once, as before.
func TestMessageIsTypedIntoASessionWithoutAFirstPrompt(t *testing.T) {
	t.Parallel()
	m, typed := openingFixture(t, false, time.Now())
	in := queuedInput()
	m.typeInput(t.Context(), in, map[string]time.Time{}, nil)
	if len(*typed) != 1 || in.Status != ws1.InputTyped {
		t.Fatalf("typed %q, status %s: want the message typed", *typed, in.Status)
	}
}

// The host has typed an input that Orchestrator still sees as queued.
// A successor flag on the following input must not stop it or stop later.
func TestSuccessorInputKeepsAnUnreportedHostTurn(t *testing.T) {
	t.Parallel()
	m, typed, runtime := successionOpeningFixture(t)
	first, next := queuedInput(), queuedInput()
	next.CommandID = "next"
	next.Args.StopForSuccession = true
	m.typeInput(t.Context(), first, nil, nil)
	if first.Status != ws1.InputTyped {
		t.Fatalf("first input was not typed: %+v", first)
	}
	m.typeInput(t.Context(), next, nil, []*hostInput{first, next})
	if runtime.stops != 0 || len(*typed) != 1 || next.Status != ws1.InputQueued || next.Args.StopForSuccession {
		t.Fatalf("successor overtook unreported host input: typed %q, next %+v", *typed, next)
	}
	first.Status = ws1.InputAnswered
	m.typeInput(t.Context(), next, nil, []*hostInput{first, next})
	if len(*typed) != 2 || next.Status != ws1.InputTyped {
		t.Fatalf("successor did not reach the running session: typed %q, next %+v", *typed, next)
	}
}

type successionRuntime struct {
	typedRuntime
	stops int
}

func (r *successionRuntime) Stop(context.Context, string) error {
	r.stops++
	return nil
}

type idleSuccessionTracker struct{ identityJournalTracker }

func (*idleSuccessionTracker) Open() bool { return false }

type successionJournals struct {
	workJournals
	path string
}

func (j successionJournals) Find(string, string, string) (string, error) { return j.path, nil }
func (successionJournals) Track(string, string, int64) (ports.JournalTracker, error) {
	return &idleSuccessionTracker{}, nil
}

func successionOpeningFixture(t *testing.T) (*WorkSessions, *[]string, *successionRuntime) {
	t.Helper()
	m, typed := openingFixture(t, false, time.Now())
	runtime := &successionRuntime{typedRuntime: m.cfg.Runtime.(typedRuntime)}
	m.cfg.Runtime = runtime
	m.cfg.Journals = successionJournals{path: filepath.Join(t.TempDir(), "known.jsonl")}
	m.key(legacyKey).NativeID = "native"
	return m, typed, runtime
}

// A terminal that is briefly not ready does not turn the message back to the retired model.
func TestSuccessorInputWaitsForATerminalThatIsNotReady(t *testing.T) {
	t.Parallel()
	m, typed, runtime := successionOpeningFixture(t)
	in := queuedInput()
	in.Args.StopForSuccession = true
	m.mu.Lock()
	m.keyed[in.Args.Key] = time.Now().Add(time.Hour) // a person types in the terminal
	m.mu.Unlock()
	m.typeInput(t.Context(), in, nil, nil)
	if runtime.stops != 0 || len(*typed) != 0 || !in.Args.StopForSuccession {
		t.Fatalf("a busy terminal: stops %d, typed %q, input %+v", runtime.stops, *typed, in)
	}
	m.mu.Lock()
	delete(m.keyed, in.Args.Key)
	m.mu.Unlock()
	m.typeInput(t.Context(), in, nil, nil)
	if runtime.stops != 1 || len(*typed) != 0 || in.Reason != ws1.FallbackModelChanged {
		t.Fatalf("the message ran on the retired model: stops %d, typed %q, input %+v", runtime.stops, *typed, in)
	}
}

func TestSuccessorInputStopsOnlyAProvenIdleTerminal(t *testing.T) {
	t.Parallel()
	m, typed, runtime := successionOpeningFixture(t)
	in := queuedInput()
	in.Args.StopForSuccession = true
	m.typeInput(t.Context(), in, nil, nil)
	if runtime.stops != 1 || len(*typed) != 0 || in.Status != ws1.InputUndelivered || in.Reason != ws1.FallbackModelChanged {
		t.Fatalf("idle terminal did not stop for the successor: stops %d, typed %q, input %+v", runtime.stops, *typed, in)
	}
}
