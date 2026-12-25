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

// E4 (IMPL-073, D-156 point 6): a turn of a task session that can see an image keeps no CLI session. It starts afresh from the whole input even when
// the passport names the accepted turn, its passport names no native session whatever id the CLI reported, and the next turn starts afresh too,
// without a refusal. A resume-only turn (D-149, a deleted agent) may not start afresh: it goes on in a verified session as a text turn (E10), and is
// refused without one.
func TestAnImageTurnOfATaskSessionKeepsNoNativeSession(t *testing.T) {
	state := t.TempDir()
	home := filepath.Join(t.TempDir(), "codex-task")
	w := &Worker{cfg: Config{HostID: "h1", StateRoot: state, TaskJournals: taskJournals{dir: filepath.Join(home, "sessions"), native: "thread-1"}}, log: slog.New(slog.DiscardHandler)}
	caps := ports.Capabilities{CLIVersion: "0.169.0", BinaryDigest: "bin"}
	exec := taskExec{home: home}
	ctx := context.Background()
	journal := filepath.Join(home, "sessions", "thread-1.jsonl")
	if err := os.MkdirAll(filepath.Dir(journal), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(journal, []byte("{\"turn\":1}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	turnOf := func(images bool) ports.Turn {
		return ports.Turn{Mode: ports.TurnStart, Model: models.TestTerra, Effort: "low", UserPrompt: "the whole input", WorkToolImages: images, Workdir: filepath.Join(state, "work")}
	}
	run := func(execution, after string, images bool) (*taskTurn, ports.Turn) {
		t.Helper()
		env := taskEnv("h1", after)
		env.Payload.WorkAttempt.ExecutionRequestID = execution
		turn := turnOf(images)
		task, code := w.beginTask(ctx, env, exec, caps, &turn)
		if code != "" || task == nil {
			t.Fatalf("%s: refused %q", execution, code)
		}
		// The CLI reported thread-1, whose journal is there: a text turn's passport names it, an image turn's does not.
		w.sealTask(ctx, task, env, caps, turn, "thread-1")
		task.release()
		return task, turn
	}

	text, _ := run("ex-1", "", false)
	if saved, _ := readPassport(text.root); saved.NativeID != "thread-1" {
		t.Fatalf("a text turn's passport names %q, want its native session", saved.NativeID)
	}
	image, turn := run("ex-2", "ex-1", true)
	if image.resumed || image.reason != "image_turn" || turn.Mode != ports.TurnStart || turn.NativeHandle != "" || turn.UserPrompt != "the whole input" || image.outcome().Outcome != "reconstructed" {
		t.Fatalf("an image turn went on in the native session: %+v, %+v", image, turn)
	}
	if !turn.NoSessionPersistence() {
		t.Fatal("an image turn of a task session runs with a session file")
	}
	saved, ok := readPassport(image.root)
	if !ok || saved.NativeID != "" || saved.LastExecution != "ex-2" {
		t.Fatalf("the passport of an image turn = %+v, want no native session and the turn", saved)
	}
	next, turn := run("ex-3", "ex-2", false)
	if next.resumed || next.reason != "not_the_accepted_turn" || turn.Mode != ports.TurnStart || turn.UserPrompt != "the whole input" {
		t.Fatalf("the turn after an image turn: %+v, %+v; want a fresh start from the whole input", next, turn)
	}

	// E10: a resume-only turn (D-149, a deleted agent) may not start afresh. With a verified native session it goes on in it as a text turn: no image
	// allowance, its tool images dropped, its session kept. ex-3 was a text turn whose passport names thread-1.
	env := taskEnv("h1", "ex-3")
	env.Payload.WorkAttempt.ExecutionRequestID = "ex-4"
	env.Payload.WorkSession.ResumeOnly = true
	only := turnOf(true)
	task, code := w.beginTask(ctx, env, exec, caps, &only)
	if code != "" || task == nil || !task.resumed || only.Mode != ports.TurnResume || only.NativeHandle != "thread-1" || only.WorkToolImages || only.NoSessionPersistence() || only.ImageAllowance() != 0 {
		t.Fatalf("a resume-only image turn with a verified session: %+v %q, turn %+v", task, code, only)
	}
	w.sealTask(ctx, task, env, caps, only, "thread-1")
	task.release()
	if saved, _ := readPassport(task.root); saved.NativeID != "thread-1" {
		t.Fatalf("the resumed text turn lost its session: %+v", saved)
	}
	// Without a native session to go on in (after an image turn) a resume-only turn is refused before the CLI.
	run("ex-5", "ex-4", true)
	env = taskEnv("h1", "ex-5")
	env.Payload.WorkAttempt.ExecutionRequestID = "ex-6"
	env.Payload.WorkSession.ResumeOnly = true
	only = turnOf(true)
	if task, code := w.beginTask(ctx, env, exec, caps, &only); task != nil || code != workbridgev1.ReasonAgentDeleted {
		t.Fatalf("a resume-only image turn without a session: %+v %q", task, code)
	}
}
