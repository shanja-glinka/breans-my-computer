package hostworker

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workconvv1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workleasev1"
)

// fakeActClient answers every call with its receipt and remembers the calls it was given.
type fakeActClient struct {
	receipt workconvv1.ActReceipt
	err     error
	calls   []workconvv1.ActCall
}

func (f *fakeActClient) AssistantAct(_ context.Context, c workconvv1.ActCall) (workconvv1.ActReceipt, error) {
	f.calls = append(f.calls, c)
	return f.receipt, f.err
}

var relayTools = []string{"preview", "say", "silent", "react"}

func relayKey() workleasev1.ActionKey {
	return workleasev1.ActionKey{WorkID: "work-1", ExecutionRequestID: "exec-1", NativeTurnID: "native-1", CallID: "call-2"}
}

func relayCall(tool string, preview *workconvv1.PreviewReceipt) workconvv1.ActCall {
	return workconvv1.ActCall{
		Header: wire.V1(), ExecutionRequestID: "exec-1", NativeTurnID: "native-1", CallID: "call-2", Tool: tool,
		Arguments: json.RawMessage(`{"text":"hello"}`), Preview: preview, ActionVersion: workconvv1.AssistantActionVersion,
	}
}

func relayReceipt(outcome string) workconvv1.ActReceipt {
	return workconvv1.ActReceipt{
		Header: wire.V1(), ActionKey: relayKey(), InputSetRevision: 1, InputSetDigest: workleasev1.Digest([]byte("set")),
		RequestDigest: workleasev1.Digest([]byte("request")), Outcome: outcome, Reason: relayReason(outcome), ActionVersion: workconvv1.AssistantActionVersion,
	}
}

// relayReason is the reason a refusal carries; an applied receipt carries none.
func relayReason(outcome string) string {
	if outcome == "applied" {
		return ""
	}
	return "policy-denied"
}

func relayPreview() *workconvv1.PreviewReceipt {
	return &workconvv1.PreviewReceipt{ActionKey: relayKey(), RenderDigest: workleasev1.Digest([]byte("render"))}
}

func newRelay(t *testing.T, client AssistantActClient) (*LocalAssistantActs, *LocalFinals) {
	t.Helper()
	finals := NewLocalFinals()
	relay, err := NewLocalAssistantActs(client, finals)
	if err != nil {
		t.Fatal(err)
	}
	return relay, finals
}

func TestLocalAssistantActsRecordsAnAppliedSayAsTheFinal(t *testing.T) {
	client := &fakeActClient{receipt: relayReceipt("applied")}
	relay, finals := newRelay(t, client)
	preview := relayPreview()
	if _, err := relay.Act(t.Context(), relayTools, relayCall("say", preview)); err != nil {
		t.Fatalf("applied say: %v", err)
	}
	key, digest := finals.Final("exec-1")()
	if key == nil || *key != relayKey() || digest != preview.RenderDigest {
		t.Fatalf("final not recorded from the receipt and the preview: key=%v digest=%q", key, digest)
	}
}

// An applied silent end or reaction is the final of its attempt, under the digest of its request, which the work core keeps for a final
// that shows nothing (IMPL-083 phase 4).
func TestLocalAssistantActsRecordsSilenceAndReactionAsTheFinal(t *testing.T) {
	for _, tool := range []string{"silent", "react"} {
		receipt := relayReceipt("applied")
		relay, finals := newRelay(t, &fakeActClient{receipt: receipt})
		if _, err := relay.Act(t.Context(), relayTools, relayCall(tool, nil)); err != nil {
			t.Fatalf("%s: %v", tool, err)
		}
		if key, digest := finals.Final("exec-1")(); key == nil || *key != relayKey() || digest != receipt.RequestDigest {
			t.Fatalf("%s: final key=%v digest=%q", tool, key, digest)
		}
	}
}

func TestLocalAssistantActsRecordsNothingForRefusalsAndPreview(t *testing.T) {
	cases := []struct {
		name    string
		outcome string
		tool    string
		preview *workconvv1.PreviewReceipt
	}{
		{"denied say", "denied", "say", relayPreview()},
		{"denied silent", "denied", "silent", nil},
		{"applied preview", "applied", "preview", relayPreview()},
	}
	for _, c := range cases {
		relay, finals := newRelay(t, &fakeActClient{receipt: relayReceipt(c.outcome)})
		if _, err := relay.Act(t.Context(), relayTools, relayCall(c.tool, c.preview)); err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if key, _ := finals.Final("exec-1")(); key != nil {
			t.Fatalf("%s recorded a final", c.name)
		}
	}
}

func TestLocalAssistantActsRefusesToolsOutsideTheManifestBeforeSending(t *testing.T) {
	client := &fakeActClient{receipt: relayReceipt("applied")}
	relay, _ := newRelay(t, client)
	if _, err := relay.Act(t.Context(), []string{"preview", "say"}, relayCall("silent", nil)); !errors.Is(err, workleasev1.ErrInvalid) {
		t.Fatalf("tool outside the manifest: %v", err)
	}
	if len(client.calls) != 0 {
		t.Fatalf("a refused tool was sent %d times", len(client.calls))
	}
}

func TestLocalWorkGitHubReadKeepsTheRepresentativeTurnOpen(t *testing.T) {
	receipt := relayReceipt("applied")
	receipt.GitHub = &workbridgev1.GitHubToolOutput{Text: "selected file"}
	client := &fakeActClient{receipt: receipt}
	relay, finals := newRelay(t, client)
	call := relayCall(workbridgev1.GitHubToolName, nil)
	call.Arguments = json.RawMessage(`{"op":"repos"}`)
	if _, err := relay.Act(t.Context(), relayTools, call); err == nil || len(client.calls) != 0 {
		t.Fatal("an unconfigured relay forwarded the GitHub read")
	}
	out, err := relay.WithGitHub().Act(t.Context(), relayTools, call)
	if err != nil || len(client.calls) != 1 || out.GitHub == nil || out.GitHub.Text != receipt.GitHub.Text {
		t.Fatalf("read returned %+v %v", out, err)
	}
	if key, _ := finals.Final(call.ExecutionRequestID)(); key != nil {
		t.Fatalf("a GitHub read recorded a final: %+v", key)
	}
}

func TestLocalAssistantActsKeepsCoreErrorsAndRecordsNothing(t *testing.T) {
	relay, finals := newRelay(t, &fakeActClient{err: errors.New("core unavailable")})
	if _, err := relay.Act(t.Context(), relayTools, relayCall("say", relayPreview())); err == nil {
		t.Fatal("a failed call reported success")
	}
	if key, _ := finals.Final("exec-1")(); key != nil {
		t.Fatal("a failed call recorded a final")
	}
	if _, err := NewLocalAssistantActs(nil, NewLocalFinals()); err == nil {
		t.Fatal("a relay without a client was built")
	}
}
