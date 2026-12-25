package hostworker_test

import (
	"context"
	"log/slog"
	"reflect"
	"strings"
	"testing"
	"time"

	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/discussionv1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/orchv1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workleasev1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/hostworker"
)

// fakeLink records each candidate in the shared calls of the link and answers with err when set.
type fakeLink struct {
	l     *link
	err   error
	cands []discussionv1.Candidate
}

func (f *fakeLink) SubmitCandidate(_ context.Context, c discussionv1.Candidate) (discussionv1.CandidateReceipt, error) {
	f.l.log("f5:candidate")
	f.cands = append(f.cands, c)
	if f.err != nil {
		return discussionv1.CandidateReceipt{}, f.err
	}
	return discussionv1.CandidateReceipt{
		Header: wire.V1(), Issuer: wire.ServiceOrchestrator, RunID: c.Execution.RunID,
		AttemptID: c.Execution.AttemptID, ActionKey: c.Grant.ActionKey, BodyDigest: c.Grant.ArgsDigest, ReceiptID: "receipt-1",
	}, nil
}

// outputCLI runs the fake CLI and answers with the given body.
type outputCLI struct {
	*cli
	output string
}

func (c outputCLI) Run(ctx context.Context, turn ports.Turn, events chan<- ports.TurnEvent) (ports.TurnResult, error) {
	res, err := c.cli.Run(ctx, turn, events)
	res.Output = []byte(c.output)
	return res, err
}

// workerWith builds a registered worker whose config carries the F5 link f; a nil link leaves the host without one.
func workerWith(t *testing.T, l *link, c ports.CLIExecutor, f ports.LoopHostLink) *hostworker.Worker {
	t.Helper()
	w := hostworker.New(l, hostworker.Config{
		HostID: "h", StateRoot: t.TempDir(), Journal: journal(t), Executors: map[string]ports.CLIExecutor{"codex": c}, Backoff: time.Millisecond,
		Principals:  []ports.PrincipalInfo{{ID: "h-codex", Provider: "codex", AuthMode: "cli_login", Executors: []string{"codex"}}},
		Credentials: credentials{}, Now: func() time.Time { return time.Unix(0, generation) }, DiscussionLink: f,
	}, slog.New(slog.DiscardHandler))
	if err := w.Register(context.Background()); err != nil {
		t.Fatal(err)
	}
	return w
}

// loopHandout is a complete handout of the envelope of envelope(): the fence and the execution name the same attempt and scope.
func loopHandout() ports.DiscussionHandout {
	scope := orchv1.Scope{Surface: orchv1.DiscussionSurface, OwnerID: "owner-1", ContainerID: "container-1", AgentID: "agent-1"}
	expires := time.Unix(1<<31, 0).UTC()
	return ports.DiscussionHandout{
		Fence: orchv1.Fence{
			Binding: orchv1.LoopBinding{
				Scope: scope, BindingID: "binding-1", RouteKey: orchv1.SystemRoute, RouteEpoch: 1, BindingEpoch: 1,
				RuntimeGeneration: 1, ThreadIncarnation: "thread-1",
			},
			HostID: "h", HostGeneration: generation, PrincipalID: "h-codex", CredentialVersion: "v1",
			DispatchFence: 7, PermitID: "r", AttemptID: "a1",
		},
		GrantID: "grant-cand-1", ActionKey: ports.CandidateAction, ExpiresAt: expires,
		Execution: discussionv1.Execution{
			Route:  discussionv1.ParticipantRoute{Scope: scope, CycleID: "cycle-1", Profile: discussionv1.Profile, PinnedRef: "pin-1"},
			Origin: orchv1.OriginCoreTurn, RunID: "run-1", AttemptID: "a1", Round: 0, ProductAttempt: 1,
			FrozenRevision: "rev-1", DeadlineAt: expires,
		},
	}
}

// receiptBodies returns the bodies of the receipts the link got, one per line.
func receiptBodies(l *link) string {
	l.mu.Lock()
	defer l.mu.Unlock()
	var b strings.Builder
	for _, r := range l.receipts {
		b.Write(r.Body)
		b.WriteByte('\n')
	}
	return b.String()
}

func indexOf(calls []string, want string) int {
	for i, c := range calls {
		if c == want {
			return i
		}
	}
	return -1
}

func TestAttemptSendsItsCandidateBeforeItsResult(t *testing.T) {
	t.Parallel()
	l := &link{}
	f := &fakeLink{l: l}
	handout := loopHandout()
	env := envelope()
	env.Discussion = &handout
	w := workerWith(t, l, outputCLI{cli: &cli{l: l, digest: "x"}, output: "{}"}, f)
	w.Handle(context.Background(), env)
	got := kinds(l)
	if len(f.cands) != 1 {
		t.Fatalf("candidates = %d, calls %v, receipts %s", len(f.cands), got, receiptBodies(l))
	}
	c := f.cands[0]
	if !reflect.DeepEqual(c.Execution, handout.Execution) || c.Grant.GrantID != handout.GrantID || c.Grant.ActionKey != handout.ActionKey ||
		c.Grant.Fence != handout.Fence || !c.Grant.ExpiresAt.Equal(handout.ExpiresAt) || c.Grant.ArgsDigest != workleasev1.Digest([]byte("{}")) {
		t.Fatalf("candidate = %+v", c)
	}
	sent, result := indexOf(got, "f5:candidate"), indexOf(got, "receipt:result")
	if sent < 0 || result < 0 || sent > result || indexOf(got, "receipt:error") >= 0 {
		t.Fatalf("calls %v", got)
	}
}

// A conflicting candidate ends the run with its result, not with an error: the Orchestrator seals the conflict it stored and Core takes
// its correction branch (IMPL-083 phase 5 D05/F07).
func TestCandidateConflictEndsTheRunWithItsResult(t *testing.T) {
	t.Parallel()
	l := &link{}
	f := &fakeLink{l: l, err: ports.ErrCandidateConflict}
	handout := loopHandout()
	env := envelope()
	env.Discussion = &handout
	w := workerWith(t, l, &cli{l: l, digest: "x"}, f)
	w.Handle(context.Background(), env)
	got := kinds(l)
	if indexOf(got, "receipt:result") < 0 || indexOf(got, "receipt:error") >= 0 {
		t.Fatalf("calls %v, receipts %s", got, receiptBodies(l))
	}
}

func TestCandidateUnavailableRetriesThenFailsTheAttempt(t *testing.T) {
	t.Parallel()
	l := &link{}
	f := &fakeLink{l: l, err: wire.NewError(wire.CodeUnavailable, "")}
	handout := loopHandout()
	env := envelope()
	env.Discussion = &handout
	w := workerWith(t, l, &cli{l: l, digest: "x"}, f)
	w.Handle(context.Background(), env)
	got := kinds(l)
	if len(f.cands) != 3 || indexOf(got, "receipt:result") >= 0 || !strings.Contains(receiptBodies(l), "discussion_candidate_unavailable") {
		t.Fatalf("sends = %d, calls %v, receipts %s", len(f.cands), got, receiptBodies(l))
	}
}

// A body that cannot be a candidate is never sent, and the run ends with a present result, so the seal gives Core a present empty Result
// that it corrects instead of a failure (IMPL-083 phase 5 D05/F07). An empty output stays present too, apart from a lost transport result.
func TestOutputWithoutAJSONObjectEndsTheRunWithAPresentResult(t *testing.T) {
	t.Parallel()
	for name, output := range map[string]string{"an array": "[1]", "nothing": ""} {
		l := &link{}
		f := &fakeLink{l: l}
		handout := loopHandout()
		env := envelope()
		env.Discussion = &handout
		w := workerWith(t, l, outputCLI{cli: &cli{l: l, digest: "x"}, output: output}, f)
		w.Handle(context.Background(), env)
		if len(f.cands) != 0 || indexOf(kinds(l), "receipt:result") < 0 || indexOf(kinds(l), "receipt:error") >= 0 ||
			strings.Contains(receiptBodies(l), `"output":null`) {
			t.Fatalf("%s: sends = %d, calls %v, receipts %s", name, len(f.cands), kinds(l), receiptBodies(l))
		}
	}
}

func TestAttemptWithAnExpiredGrantIsRefusedUnsent(t *testing.T) {
	t.Parallel()
	l := &link{}
	f := &fakeLink{l: l}
	handout := loopHandout()
	handout.ExpiresAt = time.Unix(0, generation)
	env := envelope()
	env.Discussion = &handout
	w := workerWith(t, l, &cli{l: l, digest: "x"}, f)
	w.Handle(context.Background(), env)
	got := kinds(l)
	if len(got) != 1 || got[0] != "receipt:no_send" || !strings.Contains(receiptBodies(l), "discussion_grant_expired") || len(f.cands) != 0 {
		t.Fatalf("calls %v, receipts %s, sends %d", got, receiptBodies(l), len(f.cands))
	}
}

func TestHandoutWithoutAnLinkIsRefusedUnsent(t *testing.T) {
	t.Parallel()
	l := &link{}
	handout := loopHandout()
	env := envelope()
	env.Discussion = &handout
	w := workerWith(t, l, &cli{l: l, digest: "x"}, nil)
	w.Handle(context.Background(), env)
	got := kinds(l)
	if len(got) != 1 || got[0] != "receipt:no_send" || !strings.Contains(receiptBodies(l), "discussion_link_unconfigured") {
		t.Fatalf("calls %v, receipts %s", got, receiptBodies(l))
	}
}

func TestAttemptThatWouldResumeIsRefusedUnsent(t *testing.T) {
	t.Parallel()
	l := &link{}
	f := &fakeLink{l: l}
	handout := loopHandout()
	env := envelope()
	env.Discussion = &handout
	env.Payload.WantResume = true
	w := workerWith(t, l, &cli{l: l, digest: "x"}, f)
	w.Handle(context.Background(), env)
	got := kinds(l)
	if len(got) != 1 || got[0] != "receipt:no_send" || !strings.Contains(receiptBodies(l), "discussion_fresh_thread_required") {
		t.Fatalf("calls %v, receipts %s", got, receiptBodies(l))
	}
}

func TestHandoutOfAnotherAttemptOrScopeIsRefusedUnsent(t *testing.T) {
	t.Parallel()
	for name, mutate := range map[string]func(*ports.DiscussionHandout){
		"attempt": func(h *ports.DiscussionHandout) { h.Fence.AttemptID, h.Execution.AttemptID = "a2", "a2" },
		"host":    func(h *ports.DiscussionHandout) { h.Fence.HostID = "other-host" },
		// A nested fence of another registration generation than the envelope that carries it never reaches the CLI (FIN-ORCH-04).
		"generation": func(h *ports.DiscussionHandout) { h.Fence.HostGeneration = generation - 1 },
		"fence":      func(h *ports.DiscussionHandout) { h.Fence.DispatchFence = 8 },
		"principal":  func(h *ports.DiscussionHandout) { h.Fence.PrincipalID = "h-other" },
		"credential": func(h *ports.DiscussionHandout) { h.Fence.CredentialVersion = "v2" },
		"execution":  func(h *ports.DiscussionHandout) { h.Execution.AttemptID = "a2" },
		"scope":      func(h *ports.DiscussionHandout) { h.Fence.Binding.Scope.AgentID = "agent-2" },
	} {
		l := &link{}
		f := &fakeLink{l: l}
		handout := loopHandout()
		mutate(&handout)
		env := envelope()
		env.Discussion = &handout
		w := workerWith(t, l, &cli{l: l, digest: "x"}, f)
		w.Handle(context.Background(), env)
		got := kinds(l)
		if len(got) != 1 || got[0] != "receipt:no_send" || !strings.Contains(receiptBodies(l), "discussion_handout_invalid") || len(f.cands) != 0 {
			t.Fatalf("%s: calls %v, receipts %s, sends %d", name, got, receiptBodies(l), len(f.cands))
		}
	}
}
