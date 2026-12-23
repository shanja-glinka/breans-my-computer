package hostworker

import (
	"context"
	"crypto/rand"
	"errors"
	"io"
	"slices"
	"strings"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"

	"github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/loopv1"
)

const loopWriteRequestTimeout = 2 * time.Second

// Checking a live GitHub observation can take four seconds in Messenger.
// Neither the actual pipe write nor its admission gets any extra time.
func loopBasisTimeout(input loopv1.Input) time.Duration {
	if input.IsFocusReport() && strings.Contains(input.Initiative.SourceIDs[0], ":gh.") {
		return 6 * time.Second
	}
	return loopWriteRequestTimeout
}

type loopWrite struct {
	Request loopv1.WriteRequest `json:"request"`
	Acked   bool                `json:"acked,omitempty"`
	Reason  string              `json:"reason,omitempty"`
	sending bool
}

type loopWriteRefused struct{ reason string }

func (e loopWriteRefused) Error() string { return e.reason }

// loopWriteContext carries the one-shot writer into the CLI adapter without putting authority in its argv, stdin or environment.
// The adapter calls LoopWrite only after it has acquired the actual writer.
type loopWriteContext struct {
	context.Context
	loops   *AssistantLoops
	session *loopSession
	input   *loopInput
}

func loopTrace(ctx context.Context, parent string) context.Context {
	return (propagation.TraceContext{}).Extract(ctx, propagation.MapCarrier{"traceparent": parent})
}

func traceParent(ctx context.Context) string {
	carrier := propagation.MapCarrier{}
	(propagation.TraceContext{}).Inject(ctx, carrier)
	return carrier.Get("traceparent")
}

func (l *AssistantLoops) writeContext(ctx context.Context, s *loopSession, in *loopInput) context.Context {
	return loopWriteContext{Context: loopTrace(ctx, in.Args.Trace), loops: l, session: s, input: in}
}

func (c loopWriteContext) LoopWrite(operation string, size int, write func(time.Time) (int, error)) error {
	l, s, in := c.loops, c.session, c.input
	link, ok := l.cfg.Link.(orchestration.LoopBarrierLink)
	if !ok {
		return loopWriteRefused{loopWriteBarrierUnavailable}
	}
	if err := l.awaitWriteCompletion(c.Context, s, in); err != nil {
		return err
	}
	s.mu.Lock()
	if err := c.Err(); err != nil {
		s.mu.Unlock()
		return err
	}
	if loopTerminal(in.Status) || !time.Now().Before(in.Args.ExpiresAt) {
		s.mu.Unlock()
		return loopWriteRefused{"expired"}
	}
	from := min(max(in.RetryFrom, 0), len(in.Writes))
	for _, prior := range in.Writes[from:] {
		if prior.Request.Operation == operation && prior.Request.Outcome != loopv1.WriteNotWritten {
			s.mu.Unlock()
			return loopWriteRefused{"write_already_used"}
		}
	}
	if slices.Contains(in.RetryOps, operation) {
		s.mu.Unlock()
		return loopWriteRefused{"write_already_used"}
	}
	if in.LoginRetries > 0 && slices.ContainsFunc(in.Writes[:from], func(w loopWrite) bool {
		return w.Request.Operation == operation && w.Request.Outcome != loopv1.WriteNotWritten
	}) {
		// The attempt on the login that refused the turn already used this transport operation, and Messenger holds its write; a second window
		// for it would be refused as a conflict. The turn did no action (liveRequeue), so the operation goes out again on this login under a
		// fresh basis check (IMPL-087 r2).
		s.mu.Unlock()
		return c.resend(operation, size, write)
	}
	a := in.Args
	req := loopv1.WriteRequest{
		Header: wire.V1(), SessionID: a.SessionKey, CommandID: a.Input.CommandID, HostCommandID: a.HostCommandID,
		Fence: a.Fence, Basis: a.Basis, ManifestDigest: a.Manifest.Digest, Operation: operation,
		WriteNo: int64(len(in.Writes) + 1), Nonce: rand.Text(),
	}
	wasGiven := in.Given
	in.Given = true
	in.Writes = append(in.Writes, loopWrite{Request: req})
	if err := l.save(s); err != nil {
		in.Writes = in.Writes[:len(in.Writes)-1]
		in.Given = wasGiven
		s.mu.Unlock()
		return loopWriteRefused{"write_journal_unavailable"}
	}
	s.mu.Unlock()

	ctx, span := otel.Tracer("hostworker").Start(c.Context, "assistant loop write", trace.WithAttributes(
		attribute.String("command_id", req.CommandID), attribute.String("host_command_id", req.HostCommandID),
		attribute.Int64("write_no", req.WriteNo), attribute.String("operation", req.Operation),
	))
	defer span.End()
	c.Context = ctx
	response, start, err := c.askWrite(link, req, a.ExpiresAt, loopBasisTimeout(a.Input))
	if err != nil || response.ValidateFor(req) != nil {
		// The admission may have arrived. Completion with the same nonce records that no I/O was attempted.
		const reason = "write_admission_unconfirmed"
		return errors.Join(loopWriteRefused{reason}, c.recordWrite(link, req, loopv1.WriteNotWritten, reason, false))
	}
	if response.Verdict != loopv1.WriteAllowed {
		reason := response.Reason
		if response.Verdict == loopv1.WriteRecorded {
			reason = "write_already_used"
		}
		outcome := response.Outcome
		if outcome == "" {
			outcome = loopv1.WriteNotWritten
		}
		return errors.Join(loopWriteRefused{reason}, c.recordWrite(link, req, outcome, reason, true))
	}
	callerDeadline, _ := c.Deadline()
	deadline := loopPipeDeadline(start, time.Duration(response.TTLMs)*time.Millisecond, a.ExpiresAt, callerDeadline)
	if c.Err() != nil || !time.Now().Before(deadline) {
		return errors.Join(loopWriteRefused{"expired"}, c.recordWrite(link, req, loopv1.WriteNotWritten, "expired", false))
	}
	n, writeErr := write(deadline)
	outcome := loopv1.WriteUnknown
	var reason string
	switch {
	case n == size && writeErr == nil:
		outcome = loopv1.WriteWritten
	case n == 0:
		outcome = loopv1.WriteNotWritten
		reason = "write_not_written"
		writeErr = errors.Join(loopWriteRefused{reason}, writeErr)
	default:
		writeErr = errors.Join(io.ErrShortWrite, writeErr)
	}
	span.SetAttributes(attribute.String("outcome", outcome))
	return errors.Join(writeErr, c.recordWrite(link, req, outcome, reason, false))
}

// resend sends again, on the next login, a transport operation an earlier attempt of the same input already wrote (IMPL-087 r2): thread/start,
// thread/resume, turn/start or turn/steer of a turn the provider refused before any action. Messenger already holds that write, so no new
// window is asked for; the barrier confirms first that the input's handout and basis are still current (the same check the input passed
// before it was given), and the operation is recorded in the input's journal (RetryOps) before the write, so it goes out once per attempt and
// a restart finds the input given. Actions — tool calls and messages to the person — keep their own barrier: a turn that made one is never
// sent again.
func (c loopWriteContext) resend(operation string, size int, write func(time.Time) (int, error)) error {
	l, s, in := c.loops, c.session, c.input
	verdict, reason, err := l.checkBasis(c.Context, in.Args)
	if err != nil {
		return loopWriteRefused{"write_admission_unconfirmed"}
	}
	if verdict != loopv1.WriteCurrent {
		if reason == "" {
			reason = "write_refused"
		}
		return loopWriteRefused{reason}
	}
	s.mu.Lock()
	if err := c.Err(); err != nil {
		s.mu.Unlock()
		return err
	}
	if loopTerminal(in.Status) || !time.Now().Before(in.Args.ExpiresAt) {
		s.mu.Unlock()
		return loopWriteRefused{"expired"}
	}
	if slices.Contains(in.RetryOps, operation) {
		s.mu.Unlock()
		return loopWriteRefused{"write_already_used"}
	}
	wasGiven := in.Given
	in.Given = true
	in.RetryOps = append(in.RetryOps, operation)
	if err := l.save(s); err != nil {
		in.RetryOps = in.RetryOps[:len(in.RetryOps)-1]
		in.Given = wasGiven
		s.mu.Unlock()
		return loopWriteRefused{"write_journal_unavailable"}
	}
	s.mu.Unlock()
	start := time.Now()
	callerDeadline, _ := c.Deadline()
	deadline := loopPipeDeadline(start, time.Duration(loopv1.MaxWriteTTLMs)*time.Millisecond, in.Args.ExpiresAt, callerDeadline)
	if c.Err() != nil || !time.Now().Before(deadline) {
		c.unsend(operation)
		return loopWriteRefused{"expired"}
	}
	n, writeErr := write(deadline)
	switch {
	case n == size && writeErr == nil:
		return nil
	case n == 0:
		// Nothing reached the program: this attempt may send the operation again.
		c.unsend(operation)
		return errors.Join(loopWriteRefused{"write_not_written"}, writeErr)
	}
	return errors.Join(io.ErrShortWrite, writeErr)
}

// unsend drops operation from the operations this attempt sent again, after a write that sent nothing.
func (c loopWriteContext) unsend(operation string) {
	s, in := c.session, c.input
	s.mu.Lock()
	defer s.mu.Unlock()
	if i := slices.Index(in.RetryOps, operation); i >= 0 {
		in.RetryOps = slices.Delete(in.RetryOps, i, i+1)
		_ = c.loops.save(s)
	}
}

// checkBasis asks the write barrier whether the input's basis is still current before the input is marked given (IMPL-084 phase 1b-A,
// F11). The barrier reserves no window for it. It returns loopv1.WriteCurrent or the refusal reason; err means no answer came.
func (l *AssistantLoops) checkBasis(ctx context.Context, a loopv1.InputArgs) (verdict, reason string, err error) {
	return l.queryBasis(ctx, a, "")
}

// recheckPrior releases an already issued input only on an explicit response for its missing predecessor.
// A transport error, an older peer or an ordinary current basis proves nothing about ordering.
func (l *AssistantLoops) recheckPrior(ctx context.Context, s *loopSession, in *loopInput, a loopv1.InputArgs) bool {
	verdict, reason, err := l.queryBasis(ctx, a, a.PriorCommandID)
	if err != nil || verdict != loopv1.WriteRefused {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if in.Status != loopv1.StatusQueued || in.Given || in.Check {
		return false
	}
	switch reason {
	case loopv1.ReasonPriorRetired:
		in.priorRetired = true
	case loopv1.ReasonStaleBasis:
		in.Status, in.Reason = loopv1.StatusUndelivered, loopv1.FallbackBasisChanged
		if err := l.save(s); err != nil {
			in.unsaved = true
		}
	default:
		return false
	}
	return true
}

func (l *AssistantLoops) queryBasis(ctx context.Context, a loopv1.InputArgs, missing string) (verdict, reason string, err error) {
	link, ok := l.cfg.Link.(orchestration.LoopBarrierLink)
	if !ok {
		return "", "", errors.New(loopWriteBarrierUnavailable)
	}
	req := loopv1.WriteRequest{
		Header: wire.V1(), SessionID: a.SessionKey, CommandID: a.Input.CommandID, HostCommandID: a.HostCommandID,
		Fence: a.Fence, Basis: a.Basis, ManifestDigest: a.Manifest.Digest, Operation: loopv1.WriteBasisCheck, MissingPrior: missing,
		WriteNo: 1, Nonce: rand.Text(),
	}
	call, cancel := context.WithTimeout(ctx, loopBasisTimeout(a.Input))
	defer cancel()
	response, err := link.Write(call, req)
	if err != nil {
		return "", "", err
	}
	if err := response.ValidateFor(req); err != nil {
		return "", "", err
	}
	return response.Verdict, response.Reason, nil
}

// confirmBasis asks the barrier whether the input's basis is still current before the input is given (IMPL-084 phase 1b-A, F11). It returns
// proceed when the input may be given. A stale basis withdraws the input undelivered and more reports that giveNext goes on with the
// next input; any other unconfirmed answer keeps the input queued for the next step, and nothing is sent.
func (l *AssistantLoops) confirmBasis(ctx context.Context, s *loopSession, in *loopInput, args loopv1.InputArgs) (proceed, more bool) {
	verdict, reason, err := l.checkBasis(ctx, args)
	if err != nil || verdict != loopv1.WriteCurrent && reason != loopv1.ReasonStaleBasis {
		l.dropSlot(s)
		return false, false
	}
	if verdict == loopv1.WriteCurrent {
		return true, false
	}
	s.mu.Lock()
	if in.Status == loopv1.StatusQueued && !in.Check {
		in.Status, in.Reason = loopv1.StatusUndelivered, loopv1.FallbackBasisChanged
		_ = l.save(s)
	}
	s.mu.Unlock()
	l.dropSlot(s)
	return false, true
}

// basisWithdrawn ends a giveNext call whose input the basis check did not confirm; more tells whether giveNext goes on with the next input.
type basisWithdrawn struct{ more bool }

func (e basisWithdrawn) Error() string { return "the input's basis is not confirmed" }

// basisMore reports whether giveNext goes on after err, the basisWithdrawn of a basis check that did not confirm its input.
func basisMore(err error) bool {
	var w basisWithdrawn
	errors.As(err, &w)
	return w.more
}

func loopPipeDeadline(start time.Time, ttl time.Duration, deadlines ...time.Time) time.Time {
	for _, deadline := range deadlines {
		if !deadline.IsZero() {
			ttl = min(ttl, deadline.Sub(start))
		}
	}
	return start.Add(ttl)
}

func (c loopWriteContext) askWrite(link orchestration.LoopBarrierLink, req loopv1.WriteRequest, expiry time.Time, basisTimeout time.Duration) (loopv1.WriteResponse, time.Time, error) {
	var window time.Time
	for {
		if basisTimeout > loopWriteRequestTimeout {
			// A busy writer consumes the previous observation too. Probe with the same
			// identity on every try. Neither a probe nor a retry extends the write window.
			probe := req
			probe.Operation = loopv1.WriteBasisCheck
			deadline := earlier(expiry, time.Now().Add(basisTimeout))
			call, cancel := context.WithDeadline(c.Context, earlier(window, deadline))
			verified, err := link.Write(call, probe)
			cancel()
			if err == nil {
				err = verified.ValidateFor(probe)
			}
			if err != nil || verified.Verdict != loopv1.WriteCurrent {
				return verified, time.Now(), err
			}
		}
		start := time.Now()
		if window.IsZero() {
			window = earlier(expiry, start.Add(2*loopWriteRequestTimeout))
		}
		call, cancel := context.WithDeadline(c.Context, earlier(window, start.Add(loopWriteRequestTimeout)))
		response, err := link.Write(call, req)
		cancel()
		if err != nil || response.ValidateFor(req) != nil || response.Reason != "writer_busy" || time.Until(window) < 50*time.Millisecond {
			return response, start, err
		}
		select {
		case <-time.After(50 * time.Millisecond):
		case <-c.Done():
			return response, start, c.Err()
		}
	}
}

func (c loopWriteContext) recordWrite(link orchestration.LoopBarrierLink, req loopv1.WriteRequest, outcome, reason string, acked bool) error {
	s := c.session
	s.mu.Lock()
	w := c.input.findWrite(req)
	if w == nil {
		s.mu.Unlock()
		return loopv1.ErrInvalid
	}
	w.Request.Outcome, w.Reason, w.Acked, w.sending = outcome, reason, acked, true
	req = w.Request
	err := c.loops.save(s)
	if err != nil {
		c.input.unsaved = true
	}
	s.mu.Unlock()
	if err == nil && !acked {
		c.loops.reportWrite(context.WithoutCancel(c.Context), link, s, c.input, req)
	}
	s.mu.Lock()
	if current := c.input.findWrite(req); current != nil {
		current.sending = false
	}
	s.mu.Unlock()
	return err
}

func (l *AssistantLoops) reportWrite(ctx context.Context, link orchestration.LoopBarrierLink, s *loopSession, in *loopInput, req loopv1.WriteRequest) {
	call, cancel := context.WithTimeout(ctx, loopWriteRequestTimeout)
	defer cancel()
	response, err := link.Write(call, req)
	if err != nil || response.ValidateFor(req) != nil ||
		response.Verdict != loopv1.WriteRecorded && (response.Reason != "write_not_found" || req.Outcome != loopv1.WriteNotWritten) {
		return
	}
	s.mu.Lock()
	if w := in.findWrite(req); w != nil && !w.Acked {
		w.Acked = true
		if err := l.save(s); err != nil {
			w.Acked = false
		}
	}
	s.mu.Unlock()
}

// awaitWriteCompletion closes previous windows with their original nonce before a new operation is admitted.
func (l *AssistantLoops) awaitWriteCompletion(ctx context.Context, s *loopSession, in *loopInput) error {
	link, ok := l.cfg.Link.(orchestration.LoopBarrierLink)
	if !ok {
		return loopWriteRefused{loopWriteBarrierUnavailable}
	}
	for {
		s.mu.Lock()
		if in.unsaved {
			s.mu.Unlock()
			return loopWriteRefused{"write_journal_unavailable"}
		}
		var req loopv1.WriteRequest
		for _, prior := range in.Writes {
			if !prior.Acked {
				req = prior.Request
				break
			}
		}
		s.mu.Unlock()
		if req.WriteNo == 0 {
			return nil
		}
		if req.Outcome == "" || req.Outcome == loopv1.WriteUnknown {
			return loopWriteRefused{"write_already_used"}
		}
		l.reportWrite(ctx, link, s, in, req)
		s.mu.Lock()
		current := in.findWrite(req)
		closed := current != nil && current.Acked
		s.mu.Unlock()
		if closed {
			continue
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(50 * time.Millisecond):
		}
	}
}

func (in *loopInput) findWrite(req loopv1.WriteRequest) *loopWrite {
	if req.WriteNo < 1 || req.WriteNo > int64(len(in.Writes)) {
		return nil
	}
	w := &in.Writes[req.WriteNo-1]
	saved := w.Request
	if saved.Basis != nil && req.Basis != nil && *saved.Basis == *req.Basis {
		saved.Basis = req.Basis
	}
	if saved != req {
		return nil
	}
	return w
}

func validRestoredWrites(key string, in *loopInput) bool {
	a := in.Args
	nonces := make(map[string]bool, len(in.Writes))
	for i, w := range in.Writes {
		r := w.Request
		if r.Validate() != nil || r.WriteNo != int64(i+1) || r.SessionID != key || r.SessionID != a.SessionKey ||
			r.CommandID != a.Input.CommandID || r.HostCommandID != a.HostCommandID || r.Fence != a.Fence ||
			r.ManifestDigest != a.Manifest.Digest || a.Basis == nil || *r.Basis != *a.Basis ||
			nonces[r.Nonce] || w.Acked && r.Outcome == "" {
			return false
		}
		nonces[r.Nonce] = true
	}
	return true
}

func (l *AssistantLoops) replayWrites(ctx context.Context, s *loopSession) {
	link, ok := l.cfg.Link.(orchestration.LoopBarrierLink)
	if !ok {
		return
	}
	type pending struct {
		in    *loopInput
		req   loopv1.WriteRequest
		trace string
	}
	s.mu.Lock()
	var next *pending
	for _, in := range s.st.Inputs {
		for _, w := range in.Writes {
			if !in.unsaved && !w.Acked && !w.sending && w.Request.Outcome != "" {
				next = &pending{in, w.Request, in.Args.Trace}
				break
			}
		}
		if next != nil {
			break
		}
	}
	s.mu.Unlock()
	if next != nil {
		l.reportWrite(loopTrace(ctx, next.trace), link, s, next.in, next.req)
	}
}

func (l *AssistantLoops) writeFailure(s *loopSession, in *loopInput, err error) bool {
	refused, ok := errors.AsType[loopWriteRefused](err)
	if !ok {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if loopTerminal(in.Status) {
		return true
	}
	in.Status, in.Reason = loopv1.StatusUndelivered, refused.reason
	if refused.reason == "write_already_used" {
		in.Status, in.Reason = loopv1.StatusOutcomeUnknown, "turn_lost"
	}
	s.st.LastSeq = max(s.st.LastSeq, in.Args.Input.Seq)
	if err := l.save(s); err != nil {
		in.unsaved = true
	}
	return true
}
