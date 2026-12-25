package workruntime

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workconvv1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workleasev1"
)

// expressionPreview is a preview whose relay delivers reactions: it answers each with the outcome it is given.
type expressionPreview struct {
	fakeActPreview
	outcome, reason string
	err             error
	sent            []workconvv1.ActRequest
}

func (p *expressionPreview) Expression(_ context.Context, req workconvv1.ActRequest) (workconvv1.ActReceipt, error) {
	p.sent = append(p.sent, req)
	if p.err != nil {
		return workconvv1.ActReceipt{}, p.err
	}
	digest, err := workleasev1.DigestOf(req)
	if err != nil {
		return workconvv1.ActReceipt{}, err
	}
	return workconvv1.ActReceipt{
		Header: wire.V1(), ActionKey: req.InputSet.ActionKey, InputSetRevision: req.InputSet.InputSetRevision,
		InputSetDigest: req.InputSet.Digest, RequestDigest: digest, Outcome: p.outcome, Reason: p.reason, ActionVersion: req.ActionVersion,
	}, nil
}

const reactArgs = `{"messageId":"source-1","emoji":"👍"}`

// A reaction the conversation applied closes the semantic step with nothing staged; one it refused, or one that cannot reach it,
// closes nothing and comes back to the representative as a receipt (IMPL-083 phase 4 R1).
func TestAssistantReactionIsDeliveredBeforeItsStepCloses(t *testing.T) {
	start := testStart()
	for name, tc := range map[string]struct {
		preview     AssistantPreview
		outcome     string
		reason      string
		transitions int
		delivered   int
	}{
		"applied":           {&expressionPreview{outcome: "applied"}, "applied", "", 1, 1},
		"refused":           {&expressionPreview{outcome: "denied", reason: "reaction_target"}, "denied", "reaction_target", 0, 1},
		"relay unavailable": {&expressionPreview{err: ErrAssistantPreviewUnavailable}, "denied", "expression_unavailable", 0, 1},
		"no relay":          {&fakeActPreview{}, "denied", "expression_unavailable", 0, 0},
	} {
		journal := &fakeActJournal{}
		uc := newTestAct(t, &fakeActAttempts{start: start}, journal, tc.preview)
		req := testAction(t, start, "react", "call-react", reactArgs, nil)
		got, err := uc.Execute(t.Context(), req)
		if err != nil || got.Outcome != tc.outcome || got.Reason != tc.reason || !got.Matches(req) {
			t.Fatalf("%s: %+v %v", name, got, err)
		}
		if journal.transitions != tc.transitions || len(journal.candidates) != tc.transitions || (tc.transitions == 1 && journal.candidates[0] != nil) {
			t.Fatalf("%s: transitions %d candidates %v", name, journal.transitions, journal.candidates)
		}
		if p, ok := tc.preview.(*expressionPreview); ok && len(p.sent) != tc.delivered {
			t.Fatalf("%s: delivered %d, want %d", name, len(p.sent), tc.delivered)
		}
	}
	// A failure of the relay that is not unavailability is an error, and nothing closes.
	journal := &fakeActJournal{}
	uc := newTestAct(t, &fakeActAttempts{start: start}, journal, &expressionPreview{err: errors.New("relay conflict")})
	if _, err := uc.Execute(t.Context(), testAction(t, start, "react", "call-react", reactArgs, nil)); err == nil || journal.transitions != 0 {
		t.Fatalf("a failed relay: %v, transitions %d", err, journal.transitions)
	}
	// A reaction without a message or an emoji is invalid before anything is sent.
	p := &expressionPreview{outcome: "applied"}
	uc = newTestAct(t, &fakeActAttempts{start: start}, &fakeActJournal{}, p)
	for _, args := range []string{`{"emoji":"👍"}`, `{"messageId":"source-1"}`, `{"messageId":"source-1","emoji":"👍","remove":true}`} {
		if _, err := uc.Execute(t.Context(), testAction(t, start, "react", "call-react", args, nil)); !errors.Is(err, workleasev1.ErrInvalid) {
			t.Fatalf("react %s: %v", args, err)
		}
	}
	if len(p.sent) != 0 {
		t.Fatalf("an invalid reaction was sent: %+v", p.sent)
	}
}

// A compact reaction that names no message answers the newest input of its set that has a source; a named message is kept.
func TestReactionTargetIsTheNewestSourceOfTheSet(t *testing.T) {
	set := workleasev1.InputSetReceipt{Inputs: []workleasev1.InputOrigin{{SourceMessageID: "first"}, {SourceMessageID: "second"}, {}}}
	var got map[string]string
	if err := json.Unmarshal(reactionTarget(json.RawMessage(`{"emoji":"👍"}`), set), &got); err != nil || got["messageId"] != "second" || got["emoji"] != "👍" {
		t.Fatalf("target of an unnamed reaction: %v %v", got, err)
	}
	named := json.RawMessage(`{"messageId":"first","emoji":"👍"}`)
	if string(reactionTarget(named, set)) != string(named) {
		t.Fatal("a named message was replaced")
	}
	if out := reactionTarget(json.RawMessage(`{"emoji":"👍"}`), workleasev1.InputSetReceipt{}); string(out) != `{"emoji":"👍"}` {
		t.Fatalf("a set without a source changed the call: %s", out)
	}
}
