package worksession_test

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/clisupport"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/worksession"
)

// IMPL-087 sessions v1: the journal records of a refused login, the folders of a login command, and the launch on its snapshot.

// trackLines reads the journal lines of executor written to a temporary file.
func trackLines(t *testing.T, executor string, lines ...string) []ports.SessionTurn {
	t.Helper()
	path := filepath.Join(t.TempDir(), "journal.jsonl")
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	tr, err := worksession.NewTracker(executor, path, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tr.Read(); err != nil {
		t.Fatal(err)
	}
	return tr.Turns()
}

// claudeRefused is the turn of Claude Code version whose answer is the API error entry with word (shape of samples S3, S4, S6).
func claudeRefused(t *testing.T, version, word string) ports.SessionTurn {
	t.Helper()
	turns := trackLines(t, worksession.FormatClaude,
		`{"type":"user","uuid":"u1","version":"`+version+`","message":{"role":"user","content":"say hi"}}`,
		`{"type":"assistant","uuid":"a1","version":"`+version+`","isApiErrorMessage":true,"error":"`+word+`","message":{"id":"m1","role":"assistant","model":"<synthetic>","content":[{"type":"text","text":"Please run /login"}]}}`,
	)
	if len(turns) != 1 {
		t.Fatalf("turns: %+v", turns)
	}
	return turns[0]
}

// Claude 2.1.337 ends the turn with the refusal its error word names, and the CLI's notice is never the answer; a server error or another
// version is no refusal of the login (Sol r4 R5).
func TestClaudeJournalRecordsTheRefusedLogin(t *testing.T) {
	for word, want := range map[string]clisupport.RefusalKind{
		"authentication_failed": clisupport.RefusalNeedsLogin,
		"billing_error":         clisupport.RefusalNeedsBilling,
		"rate_limit":            clisupport.RefusalLimited,
		"overloaded":            "",
		"server_error":          "",
	} {
		turn := claudeRefused(t, "2.1.337", word)
		if turn.Failure != want {
			t.Errorf("%s: failure %q, want %q", word, turn.Failure, want)
		}
		if want != "" && (!turn.Done || turn.Reply != "") {
			t.Errorf("%s: turn %+v, want it done with no answer", word, turn)
		}
	}
	// A refused payment of 2.1.355 is the word unknown with the provider's own error type; the word alone is no refusal.
	if turn := claudeRefused(t, clisupport.ClaudeChecked, `unknown","apiErrorType":"billing_error`); turn.Failure != clisupport.RefusalNeedsBilling {
		t.Fatalf("a refused payment of the checked version: %+v", turn)
	}
	if turn := claudeRefused(t, clisupport.ClaudeChecked, "unknown"); turn.Failure != "" {
		t.Fatalf("an unknown error read as a refusal: %+v", turn)
	}
	// Another shape of the type is ignored; it never discards the line.
	if turn := claudeRefused(t, clisupport.ClaudeChecked, `authentication_failed","apiErrorType":{"x":1},"y":"`); turn.Failure != clisupport.RefusalNeedsLogin {
		t.Fatalf("a type of another shape discarded the refusal: %+v", turn)
	}
	if turn := claudeRefused(t, "2.1.335", "authentication_failed"); turn.Failure != "" {
		t.Fatalf("an unverified version read a refusal: %+v", turn)
	}
}

// codexRefused is the turn of Codex version that completed with codex_error_info info (shape of sample S8).
func codexRefused(t *testing.T, version, info string) ports.SessionTurn {
	t.Helper()
	turns := trackLines(t, worksession.FormatCodex,
		`{"type":"session_meta","payload":{"id":"019a0000-0000-7000-8000-000000000001","cli_version":"`+version+`"}}`,
		`{"type":"event_msg","payload":{"type":"task_started","turn_id":"t1"}}`,
		`{"type":"event_msg","payload":{"type":"item_completed","turn_id":"t1","item":{"type":"UserMessage","content":[{"type":"text","text":"say hi"}]}}}`,
		`{"type":"event_msg","payload":{"type":"task_complete","turn_id":"t1","last_agent_message":"unexpected status 401","error":{"codex_error_info":`+info+`}}}`,
	)
	if len(turns) != 1 {
		t.Fatalf("turns: %+v", turns)
	}
	return turns[0]
}

// Codex 0.175.0 marks the login by the HTTP status of its error, a usage-limit variant as the limit; a server error is no refusal, and an
// older version reads none.
func TestCodexJournalRecordsTheRefusedLogin(t *testing.T) {
	cases := map[string]clisupport.RefusalKind{
		`{"response_stream_disconnected":{"http_status_code":401}}`: clisupport.RefusalNeedsLogin,
		`{"unexpected_status":{"http_status_code":402}}`:            clisupport.RefusalNeedsBilling,
		`{"usage_limit_exceeded":{}}`:                               clisupport.RefusalLimited,
		`{"unexpected_status":{"http_status_code":503}}`:            "",
	}
	for info, want := range cases {
		turn := codexRefused(t, "0.175.0", info)
		if turn.Failure != want || !turn.Done {
			t.Errorf("%s: turn %+v, want failure %q", info, turn, want)
		}
		if want != "" && turn.Reply != "" {
			t.Errorf("%s: the error text became the answer: %q", info, turn.Reply)
		}
	}
	if turn := codexRefused(t, "0.174.0", `{"unexpected_status":{"http_status_code":401}}`); turn.Failure != "" {
		t.Fatalf("an unverified version read a refusal: %+v", turn)
	}
}

// script writes an executable shell script with body into dir.
func script(t *testing.T, dir, name, body string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+body+"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	return path
}

// The folders of a Claude login are the ones its own auth status names, also when it is signed out (exit 1); an answer that is not that
// JSON proves nothing (S7a).
func TestClaudeLoginProfileComesFromItsAuthStatus(t *testing.T) {
	dir, config := t.TempDir(), t.TempDir()
	bin := script(t, dir, "claude-work-9", `[ "$1 $2" = "auth status" ] || exit 2
printf '{"loggedIn":false,"configDirectory":"%s","projectsDirectory":"%s/projects"}\n' "`+config+`" "`+config+`"
exit 1`)
	prof, err := worksession.LoginProfiles{}.Prove(t.Context(), worksession.FormatClaude, bin, []string{"PATH=/usr/bin:/bin"})
	if err != nil || prof.ConfigDir != config || prof.JournalRoot != filepath.Join(config, "projects") || !prof.LoggedOut {
		t.Fatalf("profile %+v, %v; want the folders it named, signed out", prof, err)
	}
	other := script(t, dir, "claude-work-x", "echo 'Not logged in'; exit 1")
	if _, err := (worksession.LoginProfiles{}).Prove(t.Context(), worksession.FormatClaude, other, nil); !errors.Is(err, ports.ErrProfileUnproven) {
		t.Fatalf("a plain answer proved %v", err)
	}
}

// The folders of a Codex login are the CODEX_HOME its wrapper gives the codex it runs; a wrapper that runs Codex by an absolute path never
// reaches the stub and stays unproven (S7b, S9c).
func TestCodexLoginProfileComesFromWhatItsWrapperGivesCodex(t *testing.T) {
	dir, home := t.TempDir(), t.TempDir()
	bin := script(t, dir, "codex-work", `CODEX_HOME="`+home+`" exec codex "$@"`)
	prof, err := worksession.LoginProfiles{}.Prove(t.Context(), worksession.FormatCodex, bin, []string{"PATH=/usr/bin:/bin"})
	if err != nil || prof.ConfigDir != home || prof.JournalRoot != filepath.Join(home, "sessions") {
		t.Fatalf("profile %+v, %v; want the CODEX_HOME of the wrapper", prof, err)
	}
	direct := script(t, dir, "codex-direct", `CODEX_HOME="`+home+`" exec /nonexistent/codex "$@"`)
	if _, err := (worksession.LoginProfiles{}).Prove(t.Context(), worksession.FormatCodex, direct, []string{"PATH=/usr/bin:/bin"}); !errors.Is(err, ports.ErrProfileUnproven) {
		t.Fatalf("a wrapper bypassing the stub proved %v", err)
	}
	if _, err := (worksession.LoginProfiles{}).Prove(t.Context(), worksession.FormatCodex, "codex-work", nil); !errors.Is(err, ports.ErrProfileUnproven) {
		t.Fatalf("a relative command proved %v", err)
	}
}

// A pane on a login starts its snapshot under the name it is invoked by; a relative executable is refused.
func TestLaunchAsRunsTheSnapshotOfTheLogin(t *testing.T) {
	l := realLauncher(t)
	snap := "/state/logins/dddd-1/claude-work-2"
	launch, err := l.LaunchAs(launchArgs("claude", ""), "/work", t.TempDir(), "", ports.LaunchAccount{CLI: snap})
	if err != nil {
		t.Fatalf("LaunchAs: %v", err)
	}
	if !strings.Contains(strings.Join(launch.Argv, " "), snap+" ") || strings.Contains(strings.Join(launch.Argv, " "), "/opt/claude ") {
		t.Fatalf("argv %v, want the snapshot instead of the launcher's CLI", launch.Argv)
	}
	if _, err := l.LaunchAs(launchArgs("claude", ""), "/work", t.TempDir(), "", ports.LaunchAccount{CLI: "claude-work-2"}); !errors.Is(err, worksession.ErrUnverified) {
		t.Fatalf("a relative CLI: %v", err)
	}
}

// A rollout read from the end it had when it was first watched still knows its version from its header: a 401 of Codex 0.175.0 after the
// offset is read as a refusal of the login (code review, Codex blocker).
func TestCodexRefusalIsReadFromAnOffset(t *testing.T) {
	head := strings.Join([]string{
		`{"type":"session_meta","payload":{"id":"019a0000-0000-7000-8000-000000000001","cli_version":"0.175.0"}}`,
		`{"type":"event_msg","payload":{"type":"task_started","turn_id":"t0"}}`,
		`{"type":"event_msg","payload":{"type":"task_complete","turn_id":"t0","last_agent_message":"earlier"}}`,
	}, "\n") + "\n"
	tail := strings.Join([]string{
		`{"type":"event_msg","payload":{"type":"task_started","turn_id":"t1"}}`,
		`{"type":"event_msg","payload":{"type":"item_completed","turn_id":"t1","item":{"type":"UserMessage","content":[{"type":"text","text":"say hi"}]}}}`,
		`{"type":"event_msg","payload":{"type":"task_complete","turn_id":"t1","last_agent_message":"unexpected status 401","error":{"codex_error_info":{"unexpected_status":{"http_status_code":401}}}}}`,
	}, "\n") + "\n"
	path := filepath.Join(t.TempDir(), "rollout.jsonl")
	if err := os.WriteFile(path, []byte(head+tail), 0o600); err != nil {
		t.Fatal(err)
	}
	tr, err := worksession.NewTracker(worksession.FormatCodex, path, int64(len(head)))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tr.Read(); err != nil {
		t.Fatal(err)
	}
	turns := tr.Turns()
	if tr.Version() != "0.175.0" || len(turns) != 1 || turns[0].Failure != clisupport.RefusalNeedsLogin {
		t.Fatalf("version %q, turns %+v; want the 401 read as needs_login", tr.Version(), turns)
	}
}
