package claudesession

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
)

func TestEscapeCwd(t *testing.T) {
	for in, want := range map[string]string{
		"/private/tmp/impl083/claude-probe/cwd": "-private-tmp-impl083-claude-probe-cwd",
		"/tmp/тест":                             "-tmp-----",
		"/🙂":                                    "---",
	} {
		if got := escapeCwd(in); got != want {
			t.Fatalf("escapeCwd(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestUserMessagesFromJournal(t *testing.T) {
	h := newHarness(t, 20*time.Millisecond)
	fixture, err := os.ReadFile(filepath.Join("testdata", "journal.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	id := "11111111-2222-4333-8444-555555555555"
	dir := filepath.Join(h.cfgDir, "projects", "any-project")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	fixture = append([]byte(lineOf(map[string]string{"type": "mode", "sessionId": id})+"\n"), fixture...)
	if err := os.WriteFile(filepath.Join(dir, id+".jsonl"), fixture, 0o600); err != nil {
		t.Fatal(err)
	}
	msgs, err := h.srv.UserMessages(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	want := []ports.ThreadUserMessage{
		{ClientMessageID: "u1", TurnID: "u1", TurnStatus: "completed"},
		{ClientMessageID: "u2", TurnID: "u1", TurnStatus: "completed"},
		{ClientMessageID: "u3", TurnID: "u3", TurnStatus: "failed"},
	}
	if !slices.Equal(msgs, want) {
		t.Fatalf("UserMessages = %+v, want %+v", msgs, want)
	}
	if _, err := h.srv.UserMessages(context.Background(), "99999999-2222-4333-8444-555555555555"); !errors.Is(err, ports.ErrThreadNotFound) {
		t.Fatalf("journal of an unknown thread: %v", err)
	}
	if _, err := h.srv.UserMessages(context.Background(), "../escape"); err == nil {
		t.Fatal("a thread id with a path separator was accepted")
	}
}

func TestUserMessagesMarksRunningTurnInProgress(t *testing.T) {
	h := newHarness(t, 20*time.Millisecond)
	id := h.startThread()
	fixture, err := os.ReadFile(filepath.Join("testdata", "journal.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	h.writeReadyJournal(id, string(fixture))
	h.startTurn(id, "u3", "second")
	msgs, err := h.srv.UserMessages(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	if last := msgs[len(msgs)-1]; last.ClientMessageID != "u3" || last.TurnStatus != "inProgress" {
		t.Fatalf("running turn %+v", last)
	}
	if msgs[0].TurnStatus != "completed" {
		t.Fatalf("finished turn %+v", msgs[0])
	}
}

func TestJournalDeliverySurvivesMissingTurnAttribution(t *testing.T) {
	recs, _ := readJournalRecords([]byte(`
{"type":"user","uuid":"image","turnAttributionKey":"image","promptId":"p1","message":{"content":[{"type":"image","source":{"type":"base64","data":"test"}}]}}
{"type":"assistant","uuid":"parent","promptId":"unknown-prompt","parentUuid":"image"}
{"type":"attachment","parentUuid":"parent","attachment":{"type":"queued_command","source_uuid":"attributed"}}
{"type":"attachment","parentUuid":"missing","attachment":{"type":"queued_command","source_uuid":"orphan"}}
{"type":"assistant","uuid":"end","promptId":"p1","message":{"stop_reason":"end_turn"}}
{"type":"user","uuid":"missing-prompt","turnAttributionKey":"missing-prompt","message":{"content":"hi"}}
{"type":"assistant","uuid":"untagged-end","parentUuid":"missing-prompt","message":{"stop_reason":"end_turn"}}
{"type":"user","uuid":"missing-turn","promptId":"p3","message":{"content":"hi"}}
{"type":"assistant","uuid":"end3","promptId":"p3","message":{"stop_reason":"end_turn"}}
{"type":"user","uuid":"later","turnAttributionKey":"later","promptId":"p4","message":{"content":"hi"}}
{"type":"assistant","uuid":"end4","promptId":"p4","message":{"stop_reason":"end_turn"}}
null
`), "test-session")
	msgs := parseJournal(recs)
	want := []ports.ThreadUserMessage{
		{ClientMessageID: "image", TurnID: "image", TurnStatus: "completed"},
		{ClientMessageID: "attributed", TurnID: "image", TurnStatus: "completed"},
		{ClientMessageID: "orphan", TurnStatus: "failed"},
		{ClientMessageID: "missing-prompt", TurnID: "missing-prompt", TurnStatus: "failed"},
		{ClientMessageID: "missing-turn", TurnStatus: "failed"},
		{ClientMessageID: "later", TurnID: "later", TurnStatus: "completed"},
	}
	if !slices.Equal(msgs, want) {
		t.Fatalf("journal messages = %+v, want %+v", msgs, want)
	}
}

func TestJournalPermissionErrorIsNotAbsence(t *testing.T) {
	h := newHarness(t, 20*time.Millisecond)
	const id = "unreadable"
	h.writeJournal(id, "")
	path := h.journalFile(h.cwd, id)
	parent := filepath.Dir(path)
	if err := os.Chmod(parent, 0); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := os.Chmod(parent, 0o755); err != nil {
			t.Error(err)
		}
	}()
	if _, err := os.Stat(path); !errors.Is(err, fs.ErrPermission) {
		t.Skipf("parent chmod did not restrict this test process: %v", err)
	}
	if _, err := h.srv.UserMessages(t.Context(), id); err == nil || errors.Is(err, ports.ErrThreadNotFound) {
		t.Fatalf("permission error probing unregistered thread: %v", err)
	}
	err := h.srv.ResumeThread(t.Context(), id, ports.ThreadSpec{Cwd: h.cwd})
	if err == nil || errors.Is(err, ports.ErrThreadNotFound) || h.runner.count() != 0 {
		t.Fatalf("resume with unreadable journal: %v, starts=%d", err, h.runner.count())
	}
}

func TestResumeRejectsUnreadableJournalBeforeSpawn(t *testing.T) {
	h := newHarness(t, 20*time.Millisecond)
	const id = "unreadable"
	if err := os.Mkdir(h.journalFile(h.cwd, id), 0o700); err != nil {
		t.Fatal(err)
	}
	err := h.srv.ResumeThread(t.Context(), id, ports.ThreadSpec{Cwd: h.cwd})
	if err == nil || errors.Is(err, ports.ErrThreadNotFound) || h.runner.count() != 0 {
		t.Fatalf("resume with nonregular journal: %v, starts=%d", err, h.runner.count())
	}
}

func TestJournalCompletionStaysWithinItsTurn(t *testing.T) {
	h := newHarness(t, 20*time.Millisecond)
	const id = "shared-prompt-journal"
	h.writeReadyJournal(id, `
{"type":"user","uuid":"u1","turnAttributionKey":"u1","promptId":"shared","message":{"content":"first"}}
{"type":"assistant","uuid":"early","parentUuid":"u1","promptId":"shared","message":{"stop_reason":"end_turn"}}
{"type":"attachment","parentUuid":"early","attachment":{"type":"queued_command","source_uuid":"u1-steer"}}
{"type":"user","uuid":"u2","turnAttributionKey":"u2","promptId":"shared","message":{"content":"second"}}
{"type":"attachment","promptId":"shared","attachment":{"type":"queued_command","source_uuid":"ambiguous"}}
{"type":"assistant","uuid":"own-end","parentUuid":"u2","promptId":"shared","message":{"stop_reason":"end_turn"}}
{"type":"user","uuid":"u3","turnAttributionKey":"u3","promptId":"shared","message":{"content":"third"}}
{"type":"assistant","uuid":"stale-end","parentUuid":"u1","promptId":"shared","message":{"stop_reason":"end_turn"}}
`)
	msgs, err := h.srv.UserMessages(t.Context(), id)
	want := []ports.ThreadUserMessage{
		{ClientMessageID: "u1", TurnID: "u1", TurnStatus: "failed"},
		{ClientMessageID: "u1-steer", TurnID: "u1", TurnStatus: "failed"},
		{ClientMessageID: "u2", TurnID: "u2", TurnStatus: "completed"},
		{ClientMessageID: "ambiguous", TurnStatus: "failed"},
		{ClientMessageID: "u3", TurnID: "u3", TurnStatus: "failed"},
	}
	if err != nil || !slices.Equal(msgs, want) {
		t.Fatalf("journal messages = %+v, %v, want %+v", msgs, err, want)
	}
}
