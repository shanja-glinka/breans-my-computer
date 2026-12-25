package hostclient_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/clisupport"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/hostv1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/hostclient"
)

// bodyTransport records the path and the JSON body of each request and answers with an empty object.
type bodyTransport struct {
	path string
	body string
}

func (b *bodyTransport) Post(_ context.Context, path, _ string, in, _ any) error {
	raw, err := json.Marshal(in)
	if err != nil {
		return err
	}
	b.path, b.body = path, string(raw)
	return nil
}

// TestPollCarriesTheProgramStatus checks that every poll sends the update status of the personal program, and that a client
// without a source sends the same body as before, with no program field.
func TestPollCarriesTheProgramStatus(t *testing.T) {
	t.Parallel()
	since := time.Date(2026, 10, 14, 9, 30, 0, 0, time.UTC)
	tr := &bodyTransport{}
	client := hostclient.New(tr, "host").WithProgram(func() *ports.ProgramStatus {
		return &ports.ProgramStatus{State: "failed", Reason: "payload", Since: since, CLI: []clisupport.CopyStatus{{Executor: "claude", Version: clisupport.Install("claude"), Managed: true}}}
	})
	if _, ok, err := client.Poll(context.Background()); err != nil || ok {
		t.Fatalf("poll: ok=%v err=%v", ok, err)
	}
	if tr.path != hostv1.PollPath("host") {
		t.Fatalf("path = %s", tr.path)
	}
	var sent struct {
		Program struct {
			CLI    []clisupport.CopyStatus `json:"cli"`
			State  string                  `json:"state"`
			Reason string                  `json:"reason"`
			Since  time.Time               `json:"since"`
		} `json:"program"`
	}
	if err := json.Unmarshal([]byte(tr.body), &sent); err != nil {
		t.Fatalf("body %s: %v", tr.body, err)
	}
	if sent.Program.State != "failed" || sent.Program.Reason != "payload" || !sent.Program.Since.Equal(since) || len(sent.Program.CLI) != 1 || !sent.Program.CLI[0].Managed {
		t.Fatalf("poll sent %s", tr.body)
	}

	plain := &bodyTransport{}
	if _, _, err := hostclient.New(plain, "host").Poll(context.Background()); err != nil {
		t.Fatalf("plain poll: %v", err)
	}
	if strings.Contains(plain.body, "program") {
		t.Fatalf("a client without a source sent a program field: %s", plain.body)
	}
}

// TestCommandPollCarriesTheProgramStatus checks that the command poll, which runs while every turn slot is busy, sends the
// same update status as the turn poll, and that a client without a source sends no program field (IMPL-059 B15d-2).
func TestCommandPollCarriesTheProgramStatus(t *testing.T) {
	t.Parallel()
	since := time.Date(2026, 10, 14, 9, 30, 0, 0, time.UTC)
	tr := &bodyTransport{}
	client := hostclient.New(tr, "host").WithProgram(func() *ports.ProgramStatus {
		return &ports.ProgramStatus{State: "current", Since: since}
	})
	if _, err := client.PollCommands(context.Background()); err != nil {
		t.Fatalf("command poll: %v", err)
	}
	if tr.path != hostv1.CommandsPollPath("host") {
		t.Fatalf("path = %s", tr.path)
	}
	var sent hostv1.PollRequest
	if err := json.Unmarshal([]byte(tr.body), &sent); err != nil {
		t.Fatalf("body %s: %v", tr.body, err)
	}
	if sent.V != 1 || sent.Program == nil || sent.Program.State != "current" || !sent.Program.Since.Equal(since) {
		t.Fatalf("command poll sent %s", tr.body)
	}

	plain := &bodyTransport{}
	if _, err := hostclient.New(plain, "host").PollCommands(context.Background()); err != nil {
		t.Fatalf("plain command poll: %v", err)
	}
	if strings.Contains(plain.body, "program") || plain.body != `{"v":1}` {
		t.Fatalf("a client without a source must send the header only, got %s", plain.body)
	}
}

// TestRegisterCarriesTheProgramStatus checks that the registration sends the status it is given, and omits the field when
// there is none.
func TestRegisterCarriesTheProgramStatus(t *testing.T) {
	t.Parallel()
	tr := &bodyTransport{}
	client := hostclient.New(tr, "host")
	reg := ports.HostRegistration{HostID: "host", Version: "v", Generation: 1, Program: &ports.ProgramStatus{State: "current", Since: time.Unix(0, 0).UTC()}}
	if _, _, _, err := client.Register(context.Background(), reg); err != nil {
		t.Fatalf("register: %v", err)
	}
	if !strings.Contains(tr.body, `"program":{"state":"current"`) {
		t.Fatalf("registration body %s has no program status", tr.body)
	}
	reg.Program = nil
	if _, _, _, err := client.Register(context.Background(), reg); err != nil {
		t.Fatalf("register: %v", err)
	}
	if strings.Contains(tr.body, "program") {
		t.Fatalf("registration without a status sent a program field: %s", tr.body)
	}
}

// epochTransport is a bodyTransport whose command poll answers with answer, the body that carries the listEpoch; the other polls get an empty answer.
type epochTransport struct {
	bodyTransport
	answer string
}

// Post records the request like bodyTransport and decodes answer into out for the command poll.
func (e *epochTransport) Post(ctx context.Context, path, class string, in, out any) error {
	if err := e.bodyTransport.Post(ctx, path, class, in, out); err != nil {
		return err
	}
	if path == hostv1.CommandsPollPath("host") {
		return json.Unmarshal([]byte(e.answer), out)
	}
	return nil
}

// TestPollCarriesTheLiveTurnUnits checks IMPL-084 phase 4-O6: no poll lists the live turn units before an answer carried a listEpoch; the poll
// after the command poll's answer carries the listing with that epoch, and a failed listing sends none.
func TestPollCarriesTheLiveTurnUnits(t *testing.T) {
	t.Parallel()
	const want = "\"turnUnits\":{\"epoch\":\"2026-12-08T10:00:00.25Z\",\"live\":1,\"units\":[\"threads-turn-ab\"]}"
	for _, ok := range []bool{true, false} {
		tr := &epochTransport{answer: "{\"listEpoch\":\"2026-12-08T10:00:00.25Z\",\"commands\":[]}"}
		client := hostclient.New(tr, "host").WithTurnUnits(func() ([]string, bool) { return []string{"threads-turn-ab"}, ok })
		if _, _, err := client.Poll(context.Background()); err != nil {
			t.Fatalf("poll: %v", err)
		}
		if strings.Contains(tr.body, "turnUnits") {
			t.Fatalf("a poll before any listEpoch sent a listing: %s", tr.body)
		}
		if _, err := client.PollCommands(context.Background()); err != nil {
			t.Fatalf("command poll: %v", err)
		}
		if _, _, err := client.Poll(context.Background()); err != nil {
			t.Fatalf("poll: %v", err)
		}
		if ok && !strings.Contains(tr.body, want) || !ok && strings.Contains(tr.body, "turnUnits") {
			t.Fatalf("ok=%v: the poll after the listEpoch sent %s", ok, tr.body)
		}
	}
}
