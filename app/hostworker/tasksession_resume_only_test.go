package hostworker

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/models"

	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
)

// TestAResumeOnlyTurnNeverStartsANewSession (D-149, review 2 of the archive): a turn of a deleted agent carries ResumeOnly, and the
// computer goes on with it only in the native session its passport names. Without a passport, with a passport of another turn, without the
// journal, as the first turn of a session, or with a session this computer may not read at all, the turn is refused with agent_deleted
// before the CLI is called: the turn is left as Core sent it (no start from the whole input is prepared), the root is free for the next
// turn and the passport stays as it was. The turn that can go on resumes.
func TestAResumeOnlyTurnNeverStartsANewSession(t *testing.T) {
	state := t.TempDir()
	home := filepath.Join(t.TempDir(), "codex-task")
	w := &Worker{cfg: Config{HostID: "h1", StateRoot: state, TaskJournals: taskJournals{dir: filepath.Join(home, "sessions"), native: "thread-1"}}, log: slog.New(slog.DiscardHandler)}
	caps := ports.Capabilities{CLIVersion: "0.169.0", BinaryDigest: "bin"}
	exec := taskExec{home: home}
	ctx := context.Background()
	resumeOnly := func(after string) ports.Envelope {
		e := taskEnv("h1", after)
		e.Payload.WorkSession.ResumeOnly = true
		return e
	}
	workdir := filepath.Join(w.sessionRoot(taskEnv("h1", "")), "work")
	refused := func(name string, env ports.Envelope) {
		t.Helper()
		turn := ports.Turn{Mode: ports.TurnStart, UserPrompt: "the whole input", Workdir: workdir, Model: models.TestTerra, Effort: "medium"}
		got, code := w.beginTask(ctx, env, exec, caps, &turn)
		if got != nil || code != workbridgev1.ReasonAgentDeleted {
			t.Fatalf("%s: a resume-only turn that cannot go on: %+v, %q", name, got, code)
		}
		if turn.Mode != ports.TurnStart || turn.TaskSession || turn.NativeHandle != "" {
			t.Fatalf("%s: the refused turn was prepared: %+v", name, turn)
		}
	}
	// No passport at all: the first turn the session never had.
	refused("no passport", resumeOnly("ex-1"))
	// ResumeOnly without a resume point is no valid session, and a session of another computer is not read: both are refused, not started.
	refused("first turn", resumeOnly(""))
	refused("another computer", func() ports.Envelope { e := taskEnv("h2", "ex-1"); e.Payload.WorkSession.ResumeOnly = true; return e }())

	// The accepted first turn of the session (while the agent was active) leaves its passport and journal.
	first := taskEnv("h1", "")
	first.Payload.WorkAttempt.ExecutionRequestID = "ex-1"
	turn := ports.Turn{Mode: ports.TurnStart, UserPrompt: "the whole input", Workdir: workdir, Model: models.TestTerra, Effort: "medium"}
	task, code := w.beginTask(ctx, first, exec, caps, &turn)
	if code != "" || task == nil {
		t.Fatalf("first turn: %q", code)
	}
	journal := filepath.Join(home, "sessions", "thread-1.jsonl")
	if err := os.MkdirAll(filepath.Dir(journal), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(journal, []byte("{\"turn\":1}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	w.sealTask(ctx, task, first, caps, turn, "thread-1")
	task.finish(true)
	passport, err := os.ReadFile(filepath.Join(task.root, taskPassportName))
	if err != nil {
		t.Fatal(err)
	}

	// A resume point of another turn, then a journal that is gone: refused, the passport untouched, the root free.
	refused("another turn", resumeOnly("ex-9"))
	w.cfg.TaskJournals = taskJournals{dir: filepath.Join(home, "sessions"), native: "another"}
	refused("journal missing", resumeOnly("ex-1"))
	w.cfg.TaskJournals = taskJournals{dir: filepath.Join(home, "sessions"), native: "thread-1"}
	if after, err := os.ReadFile(filepath.Join(task.root, taskPassportName)); err != nil || string(after) != string(passport) {
		t.Fatalf("a refused turn changed the passport: %v", err)
	}
	if readActive(task.root) != "" {
		t.Fatal("a refused turn left its attempt marked as running")
	}

	// The continuation of the accepted turn goes on in its native session.
	next := ports.Turn{Mode: ports.TurnStart, UserPrompt: "the whole input", Workdir: workdir, Model: models.TestTerra, Effort: "medium"}
	got, code := w.beginTask(ctx, resumeOnly("ex-1"), exec, caps, &next)
	if code != "" || got == nil || !got.resumed || next.Mode != ports.TurnResume || next.NativeHandle != "thread-1" {
		t.Fatalf("the existing session of a deleted agent does not go on: %+v, %q, %+v", got, code, next)
	}
	got.release()
}
