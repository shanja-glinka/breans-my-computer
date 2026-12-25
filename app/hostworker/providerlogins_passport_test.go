package hostworker

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/models"
	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/providerlogins"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
)

// passportOn is the login choice of a turn that runs on the login with id at generation.
func passportOn(id string, generation int64) *loginChoice {
	return &loginChoice{route: LoginRoute{Login: providerlogins.Login{ID: id, Generation: generation}}}
}

// TestATaskSessionGoesOnOnlyOnTheLoginItsPassportNames (IMPL-084 D-192 §4, r6 item 4): a computer with provider logins resumes the native
// session of a task only on the login and generation the passport names. Another login or generation is login_changed, a passport written
// without a login (an old one) is login_unknown; a resume-only turn that cannot go on is refused with agent_deleted, any other starts afresh.
func TestATaskSessionGoesOnOnlyOnTheLoginItsPassportNames(t *testing.T) {
	state := t.TempDir()
	home := filepath.Join(t.TempDir(), "codex-task")
	w := &Worker{cfg: Config{HostID: "h1", StateRoot: state, TaskJournals: taskJournals{dir: filepath.Join(home, "sessions"), native: "thread-1"}}, log: slog.New(slog.DiscardHandler)}
	caps := ports.Capabilities{CLIVersion: "0.169.0", BinaryDigest: "bin"}
	exec := taskExec{home: home}
	ctx := context.Background()
	workdir := filepath.Join(w.sessionRoot(taskEnv("h1", "")), "work")
	newTurn := func() ports.Turn {
		return ports.Turn{Mode: ports.TurnStart, UserPrompt: "the whole input", Workdir: workdir, Model: models.TestTerra, Effort: "medium"}
	}
	seal := func(login *loginChoice) {
		t.Helper()
		first := taskEnv("h1", "")
		first.Payload.WorkAttempt.ExecutionRequestID = "ex-1"
		turn := newTurn()
		task, code := w.beginTaskOn(ctx, first, exec, caps, &turn, login)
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
		w.sealTaskOn(ctx, task, first, caps, turn, "thread-1", login)
		task.finish(true)
	}
	next := func(login *loginChoice, resumeOnly bool) (*taskTurn, string, ports.Turn) {
		t.Helper()
		env := taskEnv("h1", "ex-1")
		env.Payload.WorkSession.ResumeOnly = resumeOnly
		turn := newTurn()
		task, code := w.beginTaskOn(ctx, env, exec, caps, &turn, login)
		return task, code, turn
	}

	seal(passportOn("login-a", 1))
	raw, err := os.ReadFile(filepath.Join(w.sessionRoot(taskEnv("h1", "")), taskPassportName))
	if err != nil {
		t.Fatal(err)
	}
	if p, ok := readPassport(w.sessionRoot(taskEnv("h1", ""))); !ok || p.LoginID != "login-a" || p.LoginGeneration != 1 {
		t.Fatalf("the sealed passport names login %q generation %d (%s); want login-a generation 1", p.LoginID, p.LoginGeneration, raw)
	}

	// The same login at the same generation goes on in the native session, resume-only or not.
	for _, resumeOnly := range []bool{true, false} {
		task, code, turn := next(passportOn("login-a", 1), resumeOnly)
		if code != "" || task == nil || !task.resumed || turn.Mode != ports.TurnResume || turn.NativeHandle != "thread-1" {
			t.Fatalf("the same login (resume only %t) did not resume: %+v, %q, %+v", resumeOnly, task, code, turn)
		}
		task.release()
	}

	// Another login or another generation of the same one: refused for a resume-only turn, a fresh start for any other, reason login_changed.
	for name, login := range map[string]*loginChoice{"other login": passportOn("login-b", 1), "other generation": passportOn("login-a", 2)} {
		if task, code, turn := next(login, true); task != nil || code != workbridgev1.ReasonAgentDeleted || turn.Mode != ports.TurnStart {
			t.Fatalf("%s, resume only: %+v, %q, %+v; want the agent_deleted refusal", name, task, code, turn)
		}
		task, code, turn := next(login, false)
		if code != "" || task == nil || task.resumed || task.reason != "login_changed" || turn.Mode != ports.TurnStart || turn.NativeHandle != "" {
			t.Fatalf("%s: %+v, %q, %+v; want a fresh start with login_changed", name, task, code, turn)
		}
		task.release()
	}

	// A passport written without a login (before the logins existed) is login_unknown on a computer with a registry, whatever login the turn
	// runs on, and the passport of a computer without one is judged as before.
	seal(nil)
	if task, code, _ := next(passportOn("login-a", 1), true); task != nil || code != workbridgev1.ReasonAgentDeleted {
		t.Fatalf("an old passport, resume only: %+v, %q; want the agent_deleted refusal", task, code)
	}
	task, code, turn := next(passportOn("login-a", 1), false)
	if code != "" || task == nil || task.resumed || task.reason != "login_unknown" || turn.Mode != ports.TurnStart {
		t.Fatalf("an old passport: %+v, %q, %+v; want a fresh start with login_unknown", task, code, turn)
	}
	task.release()
	if task, code, turn := next(nil, true); code != "" || task == nil || !task.resumed || turn.NativeHandle != "thread-1" {
		t.Fatalf("a computer without a login registry did not resume its old passport: %+v, %q, %+v", task, code, turn)
	} else {
		task.release()
	}
}
