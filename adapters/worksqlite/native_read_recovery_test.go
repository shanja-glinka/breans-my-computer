package worksqlite_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/ports"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workskillv1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

func TestNativeOwnPriorResultReadRecoversFromShippedSelectorAndIndexVersion(t *testing.T) {
	r := newNativeRig(t)
	const result = "Historical snapshot only: available 119 GiB at 2026-11-05 20:55:58 UTC."
	if pending := r.prepare(t, "saved-result", workbridgev1.Action{Action: workbridgev1.ActionSubmit, Text: result, Evidence: []string{"saved measurement; no fresh diagnostics"}}); pending.Status != workskillv1.StatusPending {
		t.Fatalf("submit %+v", pending)
	}
	r.report(t, workstate.ExecutionSucceeded, "saved result", "")
	r.start(t, "lead", "next-a", "next-ex")
	r.binding.Ref.ExecutionRequestID = "next-ex"
	r.binding.HostAttemptID, r.binding.HostFence = "next-host", "next-fence"
	if _, err := r.skills.Open(context.Background(), r.binding, ports.WorkParticipantSkillsVersionV1, ports.WorkParticipantSkillsV1()); err != nil {
		t.Fatal(err)
	}
	frozen, _ := r.load(t).AttemptSnapshot("next-ex")
	badList := r.call(t, "bad-list", workskillv1.OperationRead, workskillv1.ReadArgs{RequestID: "bad-list", Operation: "list_sources", ItemID: "second-root"})
	assertNativeReadRefusal(t, badList, "item_id", "second-root")
	if retryNativeRead(t, r, badList, "corrected-list").Status != workskillv1.StatusApplied {
		t.Fatal("source-list selector refusal did not provide a valid corrected call")
	}
	list := r.call(t, "sources", workskillv1.OperationRead, workskillv1.ReadArgs{RequestID: "sources", Operation: "list_sources"})
	var index work.NativeReadPage
	if err := json.Unmarshal(list.Data, &index); err != nil || list.Status != workskillv1.StatusApplied {
		t.Fatalf("source discovery %+v %v", list, err)
	}
	var prior work.NativeSourceRef
	for _, source := range index.Sources {
		if source.Kind == work.NativeSourceResult && source.ItemID == "root#+東京" {
			prior = source
		}
	}
	if prior.ID == "" {
		t.Fatalf("own previous result missing from source index: %+v", index.Sources)
	}
	bad := r.call(t, "bad-body", workskillv1.OperationRead, workskillv1.ReadArgs{RequestID: "bad-body", Operation: "read_source", ItemID: prior.ItemID, SourceKind: string(prior.Kind), SourceID: prior.ID, Version: index.Version})
	assertNativeReadRefusal(t, bad, "item_id", prior.ItemID)
	corrected := retryNativeRead(t, r, bad, "corrected-body")
	var body work.NativeReadPage
	if err := json.Unmarshal(corrected.Data, &body); err != nil || corrected.Status != workskillv1.StatusApplied || body.Source == nil {
		t.Fatalf("corrected primary read %+v %v", corrected, err)
	}
	if body.Source.ID != prior.ID || body.Source.Blocks[0].Text != result || len(body.Source.Blocks) != 2 || body.Source.Blocks[1].Text != "saved measurement; no fresh diagnostics" {
		t.Fatalf("saved primary text/evidence not returned exactly: %+v", body.Source)
	}
	stale := r.call(t, "wrong-index-version", workskillv1.OperationRead, workskillv1.ReadArgs{RequestID: "wrong-index-version", Operation: "read_source", SourceKind: string(prior.Kind), SourceID: prior.ID, Version: index.Version})
	assertNativeReadRefusal(t, stale, "version", prior.ID)
	if stale.Code != work.NativeReadStaleCode || retryNativeRead(t, r, stale, "fresh-body").Status != workskillv1.StatusApplied {
		t.Fatalf("index/source version mismatch not recoverable %+v", stale)
	}
	packet := r.call(t, "wrong-reader", workskillv1.OperationRead, workskillv1.ReadArgs{RequestID: "wrong-reader", Operation: "read_result_packet", ItemID: prior.ItemID})
	assertNativeReadRefusal(t, packet, "item_id", prior.ItemID)
	if !strings.Contains(strings.Join(packet.Recovery, " "), "not the general prior-result reader") || packet.Code != "forbidden" {
		t.Fatalf("acceptance-only reader refusal obscured primary read: %+v", packet)
	}
	after, _ := r.load(t).AttemptSnapshot("next-ex")
	if after.Context != frozen.Context {
		t.Fatal("read recovery mutated frozen context")
	}
}

func TestNativeUnavailableResultRecoversByAuthorizedSourceDiscovery(t *testing.T) {
	r := newNativeRig(t)
	leadBinding := r.binding
	r.addTask(t, "unrelated-bob-task", "bob")
	r.start(t, "bob", "foreign-result#+東京", "foreign-ex")
	r.binding = workskillv1.Binding{Ref: workskillv1.AttemptRef{WorkID: workID, ExecutionRequestID: "foreign-ex"}, HostAttemptID: "foreign-host", HostFence: "foreign-fence", HostGeneration: 1}
	if _, err := r.skills.Open(context.Background(), r.binding, ports.WorkParticipantSkillsVersionV1, ports.WorkParticipantSkillsV1()); err != nil {
		t.Fatal(err)
	}
	if pending := r.prepare(t, "bob-submit", workbridgev1.Action{Action: workbridgev1.ActionSubmit, Text: "private unrelated result"}); pending.Status != workskillv1.StatusPending {
		t.Fatalf("foreign result fixture: %+v", pending)
	}
	r.report(t, workstate.ExecutionSucceeded, "bob completed", "")
	r.binding = leadBinding
	for _, tt := range []struct{ id, code string }{
		{"nonexistent-result#+東京", "not_found"},
		{"foreign-result#+東京", "forbidden"},
		{"native-a1", "invalid_transition"}, // The current attempt exists but has no result yet.
	} {
		t.Run(tt.code, func(t *testing.T) {
			refusal := r.call(t, "unavailable-"+tt.code, workskillv1.OperationRead, workskillv1.ReadArgs{RequestID: "unavailable-" + tt.code, Operation: "read_source", SourceKind: "result", SourceID: tt.id})
			assertNativeReadRefusal(t, refusal, "source_id", tt.id)
			if refusal.Code != tt.code || strings.Contains(string(refusal.Data), tt.id) {
				t.Fatalf("unavailable identity was retained as a retry selector: %+v", refusal)
			}
			discovery := retryNativeRead(t, r, refusal, "discover-"+tt.code)
			var page work.NativeReadPage
			if err := json.Unmarshal(discovery.Data, &page); err != nil || discovery.Status != workskillv1.StatusApplied || page.Operation != work.NativeListSources || len(page.Sources) == 0 {
				t.Fatalf("returned next call did not advance authorized discovery: %+v %v", discovery, err)
			}
			for _, source := range page.Sources {
				if source.Kind == work.NativeSourceResult && source.ID == "foreign-result#+東京" {
					t.Fatal("recovery widened visibility to a foreign result")
				}
			}
			if strings.Contains(string(discovery.Data), "private unrelated result") {
				t.Fatal("recovery disclosed the foreign source body")
			}
		})
	}
}

func TestNativeMissingReadSelectorsRecoverThroughDiscovery(t *testing.T) {
	r := newNativeRig(t)
	for _, tt := range []struct {
		name, field string
		args        workskillv1.ReadArgs
	}{
		{"packet-item", "item_id", workskillv1.ReadArgs{Operation: "read_result_packet"}},
		{"source-kind", "source_kind", workskillv1.ReadArgs{Operation: "read_source", SourceID: "native-a1"}},
		{"source-id", "source_id", workskillv1.ReadArgs{Operation: "read_source", SourceKind: "result"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			tt.args.RequestID = "missing-" + tt.name
			refusal := r.call(t, tt.args.RequestID, workskillv1.OperationRead, tt.args)
			assertNativeReadRefusal(t, refusal, tt.field, "")
			discovery := retryNativeRead(t, r, refusal, "recover-missing-"+tt.name)
			var page work.NativeReadPage
			if err := json.Unmarshal(discovery.Data, &page); err != nil || discovery.Status != workskillv1.StatusApplied || page.Operation != work.NativeListSources || len(page.Sources) == 0 {
				t.Fatalf("missing required selector recovery remained malformed: %+v %v", discovery, err)
			}
		})
	}
}

func assertNativeReadRefusal(t *testing.T, response workskillv1.Response, field, target string) {
	t.Helper()
	if response.Status != workskillv1.StatusRefused || response.Effect != workskillv1.EffectNone || response.Field != field || response.TargetID != target || len(response.Recovery) == 0 {
		t.Fatalf("imprecise read refusal: %+v", response)
	}
}

func retryNativeRead(t *testing.T, r *nativeRig, response workskillv1.Response, id string) workskillv1.Response {
	t.Helper()
	var recovery struct {
		Tool                 string               `json:"tool"`
		Retry                workskillv1.ReadArgs `json:"retry"`
		NewRequestIDRequired bool                 `json:"new_request_id_required"`
	}
	if err := json.Unmarshal(response.Data, &recovery); err != nil {
		t.Fatal(err)
	}
	if recovery.Tool != workskillv1.OperationRead || !recovery.NewRequestIDRequired || recovery.Retry.RequestID != "" || recovery.Retry.ItemID != "" || recovery.Retry.Version != "" || recovery.Retry.Cursor != "" {
		t.Fatalf("invalid fresh retry contract: %+v", recovery)
	}
	recovery.Retry.RequestID = id
	return r.call(t, id, recovery.Tool, recovery.Retry)
}
