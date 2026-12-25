package hostworker

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/loopv1"
)

type liveFocusBarrier struct {
	*fakeBarrier
	observation time.Duration
}

func (b liveFocusBarrier) Write(ctx context.Context, req loopv1.WriteRequest) (loopv1.WriteResponse, error) {
	if req.Operation == loopv1.WriteBasisCheck {
		select {
		case <-ctx.Done():
			return loopv1.WriteResponse{}, ctx.Err()
		case <-time.After(b.observation):
		}
	}
	result, err := b.fakeBarrier.Write(ctx, req)
	if result.Reason == "writer_busy" {
		b.refusal = ""
	}
	return result, err
}

func TestFocusLiveObservationPrecedesWriteWindow(t *testing.T) {
	claim := protectedClaim(t, "focus-host-command", 1)
	if loopBasisTimeout(claim.Input) != loopWriteRequestTimeout {
		t.Fatal("ordinary request timeout changed")
	}
	claim.Input.Kind = loopv1.KindInitiative
	claim.Input.Initiative = &loopv1.InitiativeInput{X05: 3, SlotID: "once", SourceIDs: []string{"focus:grant:gh.901.10.123.1"}}
	cmd := loopv1.WriteRequest{
		Header: wire.V1(), CommandID: claim.Input.CommandID, HostCommandID: claim.HostCommandID,
		SessionID: claim.SessionKey, Fence: claim.Fence, ManifestDigest: claim.Manifest.Digest, WriteNo: 1, Nonce: "fresh",
		Basis: claim.Basis, Operation: loopv1.WriteTurnStart,
	}
	link := liveFocusBarrier{fakeBarrier: &fakeBarrier{ttl: loopv1.MaxWriteTTLMs}, observation: 2250 * time.Millisecond}
	call := loopWriteContext{Context: t.Context()}
	timeout := loopBasisTimeout(claim.Input)
	before := time.Now()
	response, start, err := call.askWrite(link, cmd, claim.ExpiresAt, timeout)
	if err != nil || response.Verdict != loopv1.WriteAllowed || response.TTLMs != loopv1.MaxWriteTTLMs || start.Sub(before) < link.observation {
		t.Fatalf("slow check consumed the admission: response=%+v err=%v", response, err)
	}
	if len(link.basisChecks) != 1 || len(link.writes) != 1 || link.basisChecks[0].Nonce != link.writes[0].Nonce || link.writes[0].Operation != loopv1.WriteTurnStart {
		t.Fatal("probe or write used a different identity")
	}
	link.refusal = "writer_busy"
	before = time.Now()
	response, start, err = call.askWrite(link, cmd, claim.ExpiresAt, timeout)
	if err != nil || response.Verdict != loopv1.WriteAllowed || len(link.basisChecks) != 3 || len(link.writes) != 3 ||
		start.Sub(before) < 2*link.observation || link.basisChecks[2].Nonce != cmd.Nonce || link.writes[2].Nonce != cmd.Nonce {
		t.Fatalf("busy retry skipped verification: response=%+v err=%v checks=%d", response, err, len(link.basisChecks))
	}
	link.observation = 0
	link.basisRefusal = loopv1.ReasonStaleBasis
	response, _, err = call.askWrite(link, cmd, claim.ExpiresAt, timeout)
	if err != nil || response.Verdict != loopv1.WriteRefused || len(link.writes) != 3 {
		t.Fatal("refusal reached write admission")
	}
}

func TestFocusProviderSeesOnlyReportTool(t *testing.T) {
	claim := protectedClaim(t, "focus-host-command", 1)
	tools := len(claim.Manifest.Tools)
	if tools < 2 || len(providerLoopManifest(claim).Tools) != tools {
		t.Fatal("ordinary tools missing")
	}
	claim.Input.Kind = loopv1.KindInitiative
	claim.Input.Initiative = &loopv1.InitiativeInput{X05: 3, SlotID: "once", SourceIDs: []string{"focus:grant:due.123"}}
	spec := new(AssistantLoops).threadSpec("test", providerLoopManifest(claim))
	if len(spec.DynamicTools) != 1 || spec.DynamicTools[0].Name != loopv1.ToolSay || len(claim.Manifest.Tools) != tools {
		t.Fatal("focus turn disclosed unrelated tools or mutated the frozen catalogue")
	}
}

func TestFocusOnlyExplicitSilenceIsQuiet(t *testing.T) {
	for _, outcome := range []string{"silent", "unconfirmed", "published"} {
		t.Run(outcome, func(t *testing.T) {
			f := newLoopFixture(t, "", 0, nil)
			a := loopArgs("s1", "c1", 1, "focus")
			a.Input.Kind = loopv1.KindInitiative
			a.Input.SourceMessageID, a.Input.SourceRevision, a.Input.Position = "source", 1, 1
			a.Input.Initiative = &loopv1.InitiativeInput{X05: 3, SlotID: "once", SourceIDs: []string{"focus:grant:gh.901.10.123.1"}}
			f.send(t, a)
			eventually(t, "delivered", func() bool { return f.status("c1") == loopv1.StatusDelivered })
			srv := f.launcher.last()
			if outcome != "silent" {
				f.link.mu.Lock()
				f.link.lose = outcome == "unconfirmed"
				f.link.mu.Unlock()
				got := srv.tools(t.Context(), ports.ToolCall{ThreadID: "thread-1", TurnID: "turn-1", CallID: "call-1", Tool: loopv1.ToolSay, Arguments: json.RawMessage(`{"text":"Проверка","replyTo":1,"purpose":"report","wantsReply":false,"topic":"CI"}`)})
				if got.Success != (outcome == "published") || len(f.link.all()) == 0 {
					t.Fatalf("tool did not reach delivery: %+v", got)
				}
			}
			srv.finish("thread-1", "private final reasoning")
			eventually(t, "done", func() bool { return f.status("c1") == loopv1.StatusDone })
			if quiet := f.reports.last("c1").Reason == loopv1.ReasonFocusQuiet; quiet != (outcome == "silent") {
				t.Fatalf("quiet verdict disagrees with %s", outcome)
			}
			for _, a := range f.link.all() {
				if a.HostFinal {
					t.Fatal("focus turn tried to publish unapproved prose")
				}
			}
		})
	}
}
