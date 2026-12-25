package hostworker

import (
	"context"
	"log/slog"
	"testing"
	"time"

	orch "github.com/shanja-glinka/agent-threads/services/main/internal/domain/orchestration"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	ws1 "github.com/shanja-glinka/agent-threads/services/main/internal/wire/worksessionv1"
)

// fastCodexRuntime is a Codex that names its session before Start returns,
// as a fast CLI (or the fake agent) does: the rollout starts at started.
type fastCodexRuntime struct {
	ports.WorkSessionRuntime
	started time.Time
	dir     string
}

func (r *fastCodexRuntime) List(context.Context) ([]orch.LiveWorkSession, error) { return nil, nil }

func (r *fastCodexRuntime) Start(_ context.Context, s ports.WorkSessionSpec) error {
	time.Sleep(2 * time.Millisecond)
	r.started, r.dir = time.Now(), s.Dir
	time.Sleep(2 * time.Millisecond)
	return nil
}

// rolloutJournals finds the runtime's rollout like the Codex journal does:
// in the session's folder, started no earlier than since.
type rolloutJournals struct {
	ports.SessionJournals
	runtime *fastCodexRuntime
	id      string
}

func (j rolloutJournals) Dir(string) string { return "sessions" }

func (j rolloutJournals) Discover(_, _, dir string, since time.Time, _ map[string]bool) (nativeID, path string) {
	if dir != j.runtime.dir || j.runtime.started.Before(since) {
		return "", ""
	}
	return j.id, "/rollout-" + j.id + ".jsonl"
}

type plainCodexLauncher struct{}

func (plainCodexLauncher) Launch(ws1.StartArgs, string, string, string) (ports.InteractiveLaunch, error) {
	return ports.InteractiveLaunch{Argv: []string{"/usr/bin/codex", "--no-daemon"}}, nil
}

func (plainCodexLauncher) PrivateFiles(string) []string { return nil }

// TestCodexSessionOpenedWithoutTaskFindsItsRollout: a Codex session opened
// without a task names its rollout itself, at once; the host finds it by the
// rollout's start time, which is never before the session's start (the
// stand's main Codex session once never answered the chat: the start time
// was taken after the CLI had already written its rollout).
func TestCodexSessionOpenedWithoutTaskFindsItsRollout(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	key := "a1b2c3d4e5f6a7b9c0d1"
	id := "01a10c0a-7e72-7800-bfa9-9ac7caf6d8ca"
	runtime := &fastCodexRuntime{}
	m, err := NewWorkSessions(WorkSessionsConfig{
		Runtime: runtime, Launcher: plainCodexLauncher{}, Link: nilLink{}, Root: root, InputTimeout: time.Minute, QuestionGrace: time.Second,
		Principals: []ports.PrincipalInfo{{ID: "p", AuthMode: "fake", Executors: []string{"codex"}}}, Journals: rolloutJournals{runtime: runtime, id: id},
		Versions: map[string]string{"codex": "0.159.2"},
	}, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	if reason := m.start(t.Context(), "p", ws1.StartArgs{SessionID: "s", Key: key, Executor: "codex", Profile: "read"}); reason != "" {
		t.Fatalf("start: %s", reason)
	}
	if got := m.nativeID(key); got != id {
		t.Fatalf("native id %q, want %q", got, id)
	}
}
