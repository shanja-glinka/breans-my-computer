package workapi

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"path/filepath"
	"testing"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workv1"
)

// count returns the number of command requests the fake received.
func (f *fakeCommands) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.seen)
}

// sendRaw sends body as one request document to the socket at path and decodes the answer.
func sendRaw(t *testing.T, path, body string) workv1.Response {
	t.Helper()
	var d net.Dialer
	conn, err := d.DialContext(context.Background(), "unix", path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	if _, err := conn.Write([]byte(body)); err != nil {
		t.Fatal(err)
	}
	if err := conn.(*net.UnixConn).CloseWrite(); err != nil {
		t.Fatal(err)
	}
	raw, err := io.ReadAll(conn)
	if err != nil {
		t.Fatal(err)
	}
	var resp workv1.Response
	if err := json.Unmarshal(raw, &resp); err != nil {
		t.Fatalf("answer %q: %v", raw, err)
	}
	return resp
}

// TestEnvelopeWithAnUndeclaredFieldIsRefusedBeforeAnyUseCase checks that a request whose envelope names a field
// the protocol does not declare is refused with invalid_request, and that no use case runs for it. The first
// body is the case of a stop next to a dry_run flag, which used to run the stop.
func TestEnvelopeWithAnUndeclaredFieldIsRefusedBeforeAnyUseCase(t *testing.T) {
	cmds := &fakeCommands{}
	catalog := &fakeCatalog{ids: []string{"w1"}}
	path := startServer(t, Deps{Commands: cmds, Registrar: &fakeRegistrar{}, States: &fakeStates{}, Catalog: catalog})
	bodies := []string{
		`{"v":1,"op":"stop","work_id":"w1","command_id":"c1","actor":"owner","payload":{"item_id":"i1"},"dry_run":true}`,
		`{"v":1,"op":"works","dry_run":true}`,
		`{"v":1,"op":"stop","work_id":"w1","command_id":"c1"} {"v":1}`,
		`{"v":1,"op":"stop","work_id":"w1","command_id":"c1"}}`,
		``,
		`[]`,
	}
	for _, body := range bodies {
		resp := sendRaw(t, path, body)
		if resp.Error == nil || resp.Error.Code != workv1.CodeInvalidRequest {
			t.Errorf("body %q: %+v; want invalid_request", body, resp)
		}
	}
	if n := cmds.count(); n != 0 {
		t.Fatalf("refused requests reached the command use case %d times", n)
	}
	if n := catalog.count(); n != 0 {
		t.Fatalf("refused requests reached the works use case %d times", n)
	}
}

// TestEnvelopeWithTrailingWhitespaceIsAccepted checks that a request followed only by whitespace is a valid request.
func TestEnvelopeWithTrailingWhitespaceIsAccepted(t *testing.T) {
	catalog := &fakeCatalog{ids: []string{"w1"}}
	path := startServer(t, Deps{Commands: &fakeCommands{}, Registrar: &fakeRegistrar{}, States: &fakeStates{}, Catalog: catalog})
	resp := sendRaw(t, path, "{\"v\":1,\"op\":\"works\"}\n")
	if resp.Error != nil || len(resp.Works) != 1 {
		t.Fatalf("works: %+v", resp)
	}
	if n := catalog.count(); n != 1 {
		t.Fatalf("works reached the use case %d times", n)
	}
}

// rawAnswer serves one connection: it reads the whole request, then writes reply and closes the connection. It
// returns the socket path.
func rawAnswer(t *testing.T, reply string) string {
	t.Helper()
	path := filepath.Join(shortDir(t), "raw.sock")
	ln, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer func() { _ = conn.Close() }()
		_, _ = io.Copy(io.Discard, conn)
		_, _ = conn.Write([]byte(reply))
	}()
	return path
}

// TestClientRefusesAnswersThatDoNotFitTheirOperation checks that the client returns an error for an answer that
// is not an object of this protocol version or that lacks the field its operation promises.
func TestClientRefusesAnswersThatDoNotFitTheirOperation(t *testing.T) {
	cases := []struct {
		name  string
		op    string
		reply string
	}{
		{"null", workv1.OpLoad, `null`},
		{"array", workv1.OpLoad, `[]`},
		{"empty", workv1.OpLoad, ``},
		{"not closed", workv1.OpLoad, `{"v":1`},
		{"other version", workv1.OpLoad, `{"v":2,"state":{"work":{"id":"w1"},"next_seq":1}}`},
		{"no version", workv1.OpWorks, `{"works":["w1"]}`},
		{"load without state", workv1.OpLoad, `{"v":1}`},
		{"message without message", workv1.OpMessage, `{"v":1}`},
		{"messages without messages", workv1.OpMessages, `{"v":1}`},
		{"item without item", workv1.OpItem, `{"v":1}`},
		{"question without question", workv1.OpQuestion, `{"v":1}`},
		{"result without result", workv1.OpResult, `{"v":1}`},
		{"command without receipt", workv1.OpAssign, `{"v":1}`},
	}
	ctx := context.Background()
	for _, c := range cases {
		resp, err := NewClient(rawAnswer(t, c.reply), 5*time.Second).Do(ctx, workv1.Request{Op: c.op, WorkID: "w1"})
		if err == nil {
			t.Errorf("%s: the answer was accepted: %+v", c.name, resp)
		}
	}
}

// TestClientAcceptsAnswersThatFitTheirOperation checks the answers the client must pass on: a state, an empty
// list, a failure of any operation and the receipt of a command.
func TestClientAcceptsAnswersThatFitTheirOperation(t *testing.T) {
	cases := []struct {
		name  string
		op    string
		reply string
	}{
		{"state", workv1.OpLoad, `{"v":1,"state":{"work":{"id":"w1"},"items":[],"attempts":[],"questions":[],"messages":[],"next_seq":1}}`},
		{"empty works", workv1.OpWorks, `{"v":1}`},
		{"failed load", workv1.OpLoad, `{"v":1,"error":{"code":"unknown_work","message":"x"}}`},
		{"receipt", workv1.OpAssign, `{"v":1,"receipt":{"command_id":"c1","applied":true,"at":"2026-11-02T09:00:00Z","replayed":false}}`},
		{"message text", workv1.OpMessage, `{"v":1,"message":{"id":"m1","text":"hi"}}`},
	}
	ctx := context.Background()
	for _, c := range cases {
		if _, err := NewClient(rawAnswer(t, c.reply), 5*time.Second).Do(ctx, workv1.Request{Op: c.op, WorkID: "w1"}); err != nil {
			t.Errorf("%s: %v", c.name, err)
		}
	}
}
