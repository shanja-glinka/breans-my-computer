package claudesession

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/loopv1"
)

// StartThread opens a new thread: a session with a fresh UUID, started with its own process. Its dynamic tools are served by the
// MCP listener under the thread's path.
func (s *server) StartThread(ctx context.Context, spec ports.ThreadSpec) (string, error) {
	if err := s.open(); err != nil {
		return "", err
	}
	if err := validateSpec(spec); err != nil {
		return "", err
	}
	id, err := s.newID()
	if err != nil {
		return "", err
	}
	t, created, err := s.lockThread(ctx, id)
	if err != nil {
		return "", err
	}
	defer t.unlockSpawn()
	if !created {
		return "", errors.New("claude thread id already exists")
	}
	if _, err := s.spawn(ctx, t, spec, false); err != nil {
		s.removeThread(t)
		return "", err
	}
	return t.id, nil
}

// ResumeThread loads a thread the server does not run with the same spec, by starting its process with --resume. A thread the
// server runs already is left as it is. [ports.ErrThreadNotFound] when its journal is absent or Claude reports it missing.
func (s *server) ResumeThread(ctx context.Context, threadID string, spec ports.ThreadSpec) error {
	if err := s.open(); err != nil {
		return err
	}
	if !safeID(threadID) {
		return errors.New("claude thread id is invalid")
	}
	if err := validateSpec(spec); err != nil {
		return err
	}
	t, created, err := s.lockThread(ctx, threadID)
	if err != nil {
		return err
	}
	defer t.unlockSpawn()
	if err := s.resume(ctx, t, spec); err != nil {
		if created {
			s.removeThread(t)
		}
		return err
	}
	return nil
}

// resume verifies the journal before launching a replacement process. The caller holds the spawn gate.
func (s *server) resume(ctx context.Context, t *thread, spec ports.ThreadSpec) error {
	current, err := s.lookup(t.id)
	if err != nil {
		return err
	}
	if current != t {
		return ports.ErrThreadNotFound
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	t.mu.Lock()
	p := t.proc
	changedHands := t.cwd != "" && t.spec.Hands != spec.Hands
	missing := t.resumeMissing
	running := p != nil && !p.closing && p.resumeErr == nil
	t.mu.Unlock()
	if missing {
		return errResumeMissing
	}
	if changedHands {
		return errors.New("claude session cannot change its hands profile")
	}
	if running {
		return nil
	}
	isolated := s.loginBind == "claude"
	if isolated && s.hasSpawned() {
		// A system unit ID belongs to one launch. Ask the host for a
		// new server before writing anything on behalf of this turn.
		return ports.ErrNotStarted
	}
	if p != nil {
		t.stopProcess(p)
		if errors.Is(p.resumeErr, ports.ErrThreadNotFound) {
			return p.resumeErr
		}
	}
	msgs, err := s.readUserJournal(s.workingDir(spec), t.id)
	// The journal of a unit belongs to the unit's own user and may be closed to the host: the CLI then says itself whether it has the
	// session. A journal that is not there is an answer in both cases.
	if err != nil && (!isolated || errors.Is(err, ports.ErrThreadNotFound)) {
		return err
	}
	t.mu.Lock()
	for _, msg := range msgs {
		t.written[msg.ClientMessageID] = struct{}{}
	}
	t.mu.Unlock()
	p, err = s.spawn(ctx, t, spec, true)
	if err != nil {
		return err
	}
	if err := s.awaitResume(ctx, t, p); err != nil {
		t.stopProcess(p)
		if errors.Is(p.resumeErr, ports.ErrThreadNotFound) {
			return p.resumeErr
		}
		return err
	}
	return nil
}

// awaitResume waits for an early refusal or exit. The CLI refuses an unknown session before it answers its first control request, so an
// answer to initialize ends the wait; a process that answers nothing is taken for a resumed one after the window, on the evidence of the
// journal verified before spawn.
func (s *server) awaitResume(ctx context.Context, t *thread, p *process) error {
	timer := time.NewTimer(s.resumeWindow)
	defer timer.Stop()
	ready, forget := s.greet(ctx, t, p)
	defer forget()
	select {
	case <-p.done:
	case <-ready: //nolint:errcheck // any answer ends the wait, a refusal included
	case <-timer.C:
	case <-ctx.Done():
		return ctx.Err()
	case <-s.stop.Done():
		return ports.ErrServerExited
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := s.open(); err != nil {
		return err
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if p.resumeErr != nil {
		return p.resumeErr
	}
	if t.proc != p {
		return errProcessExited
	}
	return nil
}

// greet sends the initialize request of the stream protocol to a resumed process and returns the channel of its answer; a request that
// could not be sent has none, and the process is judged by its exit or the window. forget drops the request.
func (s *server) greet(ctx context.Context, t *thread, p *process) (ready <-chan error, forget func()) {
	id, err := s.newID()
	if err != nil {
		return nil, func() {}
	}
	line, err := json.Marshal(controlRequest{Type: "control_request", RequestID: id, Request: controlBody{Subtype: "initialize"}})
	if err != nil {
		return nil, func() {}
	}
	t.sendMu.Lock()
	defer t.sendMu.Unlock()
	reply := make(chan error, 1)
	t.mu.Lock()
	if t.proc != p || p.closing {
		t.mu.Unlock()
		return nil, func() {}
	}
	t.controls[id] = pendingControl{reply: reply, greeting: true}
	done := p.startWrite(string(line))
	t.mu.Unlock()
	if t.awaitWrite(ctx, p, done) != nil {
		t.forgetControl(id)
		return nil, func() {}
	}
	return reply, func() { t.forgetControl(id) }
}

// DeleteThread ends the process of a thread and forgets it. The journal stays: the host removes it with the other files of the thread.
func (s *server) DeleteThread(ctx context.Context, threadID string) error {
	t := s.find(threadID)
	if t == nil {
		return nil
	}
	if err := t.lockSpawn(ctx, s.stop); err != nil {
		return err
	}
	defer t.unlockSpawn()
	t.mu.Lock()
	p := t.proc
	t.mu.Unlock()
	if p != nil {
		t.stopProcess(p)
	}
	s.removeThread(t)
	return nil
}

// StartTurn starts a turn with one user input: its ClientMessageID is the turn id and the uuid of the input. A thread whose
// process ended is resumed first. It fails with "turn already running" while the thread has a turn.
func (s *server) StartTurn(ctx context.Context, threadID string, in ports.TurnInput) (string, error) {
	if err := requireIDs(threadID, in.ClientMessageID); err != nil {
		return "", err
	}
	t, err := s.lookup(threadID)
	if err != nil {
		return "", err
	}
	line, err := s.prepareStart(ctx, t, in)
	if err != nil {
		return "", err
	}
	return t.sendInput(ctx, "", 0, in, line)
}

func (s *server) prepareStart(ctx context.Context, t *thread, in ports.TurnInput) (string, error) {
	if err := t.lockSpawn(ctx, s.stop); err != nil {
		return "", err
	}
	defer t.unlockSpawn()
	spec := t.snapshotSpec()
	if err := validateInputSpec(spec, in); err != nil {
		return "", err
	}
	if spec.Hands {
		in = handsInput(in)
	}
	line, err := encodeInput(in)
	if err != nil {
		return "", err
	}
	if err := s.resume(ctx, t, spec); err != nil {
		return "", err
	}
	return line, nil
}

// SteerTurn adds one user input to the running turn expectedTurnID; the process reads it inside that turn when the model reaches
// it. [ports.ErrNoActiveTurn] when the thread has no such turn running, and nothing is written then.
func (s *server) SteerTurn(ctx context.Context, threadID, expectedTurnID string, in ports.TurnInput) (string, error) {
	if err := requireIDs(threadID, expectedTurnID, in.ClientMessageID); err != nil {
		return "", err
	}
	t, err := s.lookup(threadID)
	if err != nil {
		return "", err
	}
	t.mu.Lock()
	if !t.canSteer(expectedTurnID) {
		t.mu.Unlock()
		return "", ports.ErrNoActiveTurn
	}
	spec, serial := t.spec, t.turnSerial
	t.mu.Unlock()
	if err := validateInputSpec(spec, in); err != nil {
		return "", err
	}
	if spec.Hands {
		in = handsInput(in)
	}
	line, err := encodeInput(in)
	if err != nil {
		return "", err
	}
	return t.sendInput(ctx, expectedTurnID, serial, in, line)
}

// sendInput reserves the turn, records the pending input and admits the write with no intervening writer.
func (t *thread) sendInput(ctx context.Context, expected string, serial uint64, in ports.TurnInput, line string) (string, error) {
	t.sendMu.Lock()
	defer t.sendMu.Unlock()
	t.mu.Lock()
	p, turnID, err := t.reserveInput(ctx, expected, serial, in)
	if err != nil {
		t.mu.Unlock()
		return "", err
	}
	if guard, ok := ctx.(interface {
		LoopWrite(string, int, func(time.Time) (int, error)) error
	}); ok {
		t.mu.Unlock()
		return turnID, t.writeProtectedInput(guard.LoopWrite, p, expected, serial, in.ClientMessageID, line)
	}
	done := p.startWrite(line)
	t.mu.Unlock()
	if err := t.awaitWrite(ctx, p, done); err != nil {
		return "", fmt.Errorf("claude input: %w", err)
	}
	return turnID, nil
}

// writeProtectedInput takes admission while sendMu excludes every other writer, including control messages.
func (t *thread) writeProtectedInput(admit func(string, int, func(time.Time) (int, error)) error, p *process, expected string, serial uint64, id, line string) error {
	writer, ok := p.sess.(interface {
		SupportsWriteDeadline() bool
		WriteLineUntil(string, time.Time) (int, error)
	})
	var n int
	err := errors.New("claude stdin does not support write deadlines")
	if ok && writer.SupportsWriteDeadline() {
		operation := loopv1.WriteTurnStart
		if expected != "" {
			operation = loopv1.WriteTurnSteer
		}
		err = admit(operation, len(line)+1, func(deadline time.Time) (int, error) {
			t.mu.Lock()
			stale := expected != "" && (!t.canSteer(expected) || t.turnSerial != serial)
			t.mu.Unlock()
			if stale {
				return 0, ports.ErrNoActiveTurn
			}
			var writeErr error
			n, writeErr = writer.WriteLineUntil(line, deadline)
			return n, writeErr
		})
	}
	switch {
	case n == 0:
		t.mu.Lock()
		delete(t.written, id)
		t.pending = slices.DeleteFunc(t.pending, func(input pendingInput) bool { return input.uuid == id })
		if expected == "" && t.activeTurn == id {
			t.clearTurn()
		}
		t.mu.Unlock()
	case n <= len(line):
		t.stopProcess(p)
	}
	return err
}

// reserveInput checks the send boundary and reserves the command. The caller holds both sendMu and mu.
func (t *thread) reserveInput(ctx context.Context, expected string, serial uint64, in ports.TurnInput) (*process, string, error) {
	p := t.proc
	if expected != "" && (!t.canSteer(expected) || t.turnSerial != serial) {
		return nil, "", ports.ErrNoActiveTurn
	}
	if t.resumeMissing {
		return nil, "", errResumeMissing
	}
	if p == nil || p.closing {
		return nil, "", errProcessDown
	}
	if p.resumeErr != nil {
		return nil, "", p.resumeErr
	}
	if err := ctx.Err(); err != nil {
		return nil, "", err
	}
	if err := validateInputSpec(t.spec, in); err != nil {
		return nil, "", err
	}
	if _, exists := t.written[in.ClientMessageID]; exists {
		return nil, "", errDuplicateInput
	}
	if expected == "" {
		if t.activeTurn != "" {
			return nil, "", errTurnRunning
		}
		t.activeTurn = in.ClientMessageID
		t.turnSerial++
	}
	t.written[in.ClientMessageID] = struct{}{}
	t.pending = append(t.pending, pendingInput{uuid: in.ClientMessageID, turnID: t.activeTurn})
	return p, t.activeTurn, nil
}

func validateInputSpec(spec ports.ThreadSpec, in ports.TurnInput) error {
	if in.Model != "" && in.Model != spec.Model {
		return errors.New("claude turn model differs from thread model")
	}
	if in.Effort != "" && in.Effort != spec.Effort {
		return errors.New("claude turn effort differs from thread effort")
	}
	return nil
}

func (s *server) newID() (string, error) {
	id, err := s.ids.NewID()
	if err != nil {
		return "", fmt.Errorf("claude session id: %w", err)
	}
	if !safeID(id) {
		return "", errors.New("claude generated id is invalid")
	}
	return id, nil
}

// InterruptTurn asks the process to stop the running turn turnID and waits for its answer. A turn that is not running is not an
// error. The turn then ends as interrupted, unless the model finished it successfully first.
func (s *server) InterruptTurn(ctx context.Context, threadID, turnID string) error {
	if err := requireIDs(threadID, turnID); err != nil {
		return err
	}
	t, err := s.lookup(threadID)
	if err != nil {
		return err
	}
	t.mu.Lock()
	running, serial := t.canSteer(turnID), t.turnSerial
	t.mu.Unlock()
	if !running {
		return nil
	}
	reqID, err := s.newID()
	if err != nil {
		return err
	}
	ch, err := t.sendInterrupt(ctx, turnID, serial, reqID)
	if err != nil || ch == nil {
		return err
	}
	defer t.forgetControl(reqID)
	timer := time.NewTimer(controlTimeout)
	defer timer.Stop()
	select {
	case err := <-ch:
		return err
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return errControlTimeout
	}
}

// sendInterrupt binds the request to its target under the same writer admission as user inputs. Claude's control request
// interrupts the current process turn, so a newer turn cannot be written ahead of it.
func (t *thread) sendInterrupt(ctx context.Context, turnID string, serial uint64, reqID string) (<-chan error, error) {
	line, err := json.Marshal(controlRequest{Type: "control_request", RequestID: reqID, Request: controlBody{Subtype: "interrupt"}})
	if err != nil {
		return nil, errors.New("claude interrupt is not encodable")
	}
	t.sendMu.Lock()
	defer t.sendMu.Unlock()
	t.mu.Lock()
	if !t.canSteer(turnID) || t.turnSerial != serial {
		t.mu.Unlock()
		return nil, nil
	}
	if err := ctx.Err(); err != nil {
		t.mu.Unlock()
		return nil, err
	}
	ch := make(chan error, 1)
	t.controls[reqID] = pendingControl{turnID: turnID, reply: ch}
	p := t.proc
	done := p.startWrite(string(line))
	t.mu.Unlock()
	if err := t.awaitWrite(ctx, p, done); err != nil {
		t.forgetControl(reqID)
		return nil, fmt.Errorf("claude interrupt: %w", err)
	}
	return ch, nil
}

// validateSpec refuses a spec whose dynamic tools could not be served: names outside the MCP tool name rules, duplicates, and
// schemas that are not JSON objects of type object.
func validateSpec(spec ports.ThreadSpec) error {
	seen := make(map[string]bool, len(spec.DynamicTools))
	for _, d := range spec.DynamicTools {
		if !validToolName(d.Name) || spec.Hands && d.Name == nativeGateName {
			return errors.New("claude dynamic tool name is invalid")
		}
		if seen[d.Name] {
			return errors.New("claude dynamic tool name is duplicated")
		}
		seen[d.Name] = true
		if _, err := toolSchema(d); err != nil {
			return err
		}
	}
	return nil
}

// validToolName reports a name of 1 to 64 letters, digits, underscores and hyphens.
func validToolName(name string) bool {
	if name == "" || len(name) > maxToolNameLen {
		return false
	}
	for i := range len(name) {
		c := name[i]
		if !asciiAlnum(c) && c != '_' && c != '-' {
			return false
		}
	}
	return true
}

// toolSchema returns the input schema of a dynamic tool; a tool without one declares an object.
func toolSchema(d ports.DynamicTool) (json.RawMessage, error) {
	if len(d.InputSchema) == 0 {
		return json.RawMessage(`{"type":"object"}`), nil
	}
	var m map[string]any
	if err := json.Unmarshal(d.InputSchema, &m); err != nil {
		return nil, errors.New("claude dynamic tool schema is not a JSON object")
	}
	if m["type"] != "object" {
		return nil, errors.New("claude dynamic tool schema must have type object")
	}
	return d.InputSchema, nil
}
