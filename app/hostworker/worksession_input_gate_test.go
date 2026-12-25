package hostworker

import (
	"io"
	"testing"
	"time"

	ws1 "github.com/shanja-glinka/agent-threads/services/main/internal/wire/worksessionv1"
)

// fakeTerminal is a terminal attachment that counts what was typed into it.
type fakeTerminal struct {
	typed []string
}

func (f *fakeTerminal) Read([]byte) (int, error) { return 0, io.EOF }

func (f *fakeTerminal) Close() error { return nil }

func (f *fakeTerminal) Resize(_, _ int) error { return nil }

func (f *fakeTerminal) Write(p []byte) (int, error) {
	f.typed = append(f.typed, string(p))
	return len(p), nil
}

// TestTerminalInputIsRefusedWhileTheGateIsClosed checks the barrier of a switch (IMPL-059 B15c, finding 5): while the gate is
// drained for the switch, a typed instruction is refused with server_closing and reaches no terminal, so no turn starts in a
// session that was proved idle. Once the gate opens, the same input is typed and accepted.
func TestTerminalInputIsRefusedWhileTheGateIsClosed(t *testing.T) {
	t.Parallel()
	gate := NewGate()
	acks := make(chan ws1.Frame, 4)
	term := &fakeTerminal{}
	const key = "a1b2c3d4e5f6a7b8"
	m := &WorkSessions{
		cfg:      WorkSessionsConfig{Gate: gate},
		writers:  map[string]int64{key: 5},
		attaches: map[string]*hostAttach{"att": {id: "att", key: key, control: true, att: term}},
		keyed:    map[string]time.Time{},
		out:      acks,
	}
	// The switch drains the gate: nothing is admitted until it opens again.
	if err := gate.Drain(t.Context(), time.Second); err != nil {
		t.Fatalf("drain of an idle gate: %v", err)
	}
	input := ws1.Frame{Type: ws1.FrameInput, AttachID: "att", CommandID: "c1", WriterGeneration: 5, Data: "start a turn\r"}
	m.frame(t.Context(), input)
	ack := <-acks
	if ack.Status != ws1.InputRejected || ack.Reason != ws1.ReasonServerClosing {
		t.Fatalf("input on a closed gate: status=%q reason=%q, want rejected with %q", ack.Status, ack.Reason, ws1.ReasonServerClosing)
	}
	if len(term.typed) != 0 {
		t.Fatalf("input reached the terminal on a closed gate: %q", term.typed)
	}
	gate.Open()
	input.CommandID = "c2"
	m.frame(t.Context(), input)
	ack = <-acks
	if ack.Status != ws1.InputAccepted {
		t.Fatalf("input after the gate opened: status=%q reason=%q, want accepted", ack.Status, ack.Reason)
	}
	if len(term.typed) != 1 || term.typed[0] != input.Data {
		t.Fatalf("typed after the gate opened = %q, want the instruction once", term.typed)
	}
}
