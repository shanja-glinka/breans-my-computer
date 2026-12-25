package worksqlite_test

import "testing"

func TestAssistantSayOfAnotherCallCarriesThePreviewIdentityOnce(t *testing.T) {
	f := openAssistantFixture(t)
	input := f.accept(t, 1)
	req := f.reserve(t, input)
	f.observeRunning(t, req)
	preview := assistantAction(t, req, "call-1", "say", input.Origin)
	c := assistantCandidate(t, preview)
	say := assistantAction(t, req, "call-2", "say", input.Origin)
	say.Preview = &c.Preview
	if ack, err := f.store.CommitAssistantFinal(t.Context(), say, &c, noChange); err != nil || !ack.Matches(say) || ack.Outcome != "applied" {
		t.Fatalf("say of the previewed set: %+v %v", ack, err)
	}
	if n := len(candidateEvents(t, f)); n != 1 {
		t.Fatalf("a say of another call staged %d candidates, want 1", n)
	}
	if ack, err := f.store.CommitAssistantFinal(t.Context(), say, &c, noChange); err != nil || ack.Outcome != "applied" || len(candidateEvents(t, f)) != 1 {
		t.Fatalf("replay of the say: %+v %v", ack, err)
	}
}

func TestAssistantSayOfAnotherInputSetIsRefusedWithoutWrite(t *testing.T) {
	f := openAssistantFixture(t)
	input := f.accept(t, 1)
	req := f.reserve(t, input)
	f.observeRunning(t, req)
	preview := assistantAction(t, req, "call-1", "say", input.Origin)
	c := assistantCandidate(t, preview)
	other := assistantAction(t, req, "call-2", "say", input.Origin)
	other.InputSet.InputSetRevision = 2
	digest, err := other.InputSet.SetDigest()
	if err != nil {
		t.Fatal(err)
	}
	other.InputSet.Digest = digest
	other.Preview = &c.Preview
	if _, err := f.store.CommitAssistantFinal(t.Context(), other, &c, noChange); err == nil {
		t.Fatalf("a say of another input set was accepted: %v", err)
	}
	if n := len(candidateEvents(t, f)); n != 0 {
		t.Fatalf("a refused say staged %d candidates", n)
	}
}

func TestAssistantReadSetReturnsTheJournaledSetWithItsDigest(t *testing.T) {
	f := openAssistantFixture(t)
	input := f.accept(t, 1)
	req := f.reserve(t, input)
	f.observeRunning(t, req)
	set, found, err := f.store.ReadAssistantSet(t.Context(), req.ExecutionRequestID)
	if err != nil || !found {
		t.Fatalf("journaled attempt not found: found=%v err=%v", found, err)
	}
	if set.ActionKey.NativeTurnID != "native-turn" || set.ActionKey.ExecutionRequestID != req.ExecutionRequestID ||
		set.InputSetRevision != 1 || len(set.Inputs) != 1 || set.Inputs[0].InputID != input.Origin.InputID {
		t.Fatalf("set does not name the attempt: %+v", set)
	}
	if digest, err := set.SetDigest(); err != nil || digest != set.Digest {
		t.Fatalf("set digest %q does not match %q: %v", set.Digest, digest, err)
	}
	if _, found, err := f.store.ReadAssistantSet(t.Context(), "exec-missing"); err != nil || found {
		t.Fatalf("unknown attempt: found=%v err=%v", found, err)
	}
}
