package workparticipantmcp

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
)

func TestActualHTTPReadDispatchesSourceDiscoveryAndPreservesKnownRefusal(t *testing.T) {
	t.Parallel()
	var read workReadArgs
	session, _ := connect(t, func(_ context.Context, call ports.WorkParticipantCall) (ports.WorkParticipantResponse, error) {
		if call.RequestID == "conflict#原+1" {
			return ports.WorkParticipantResponse{RequestID: call.RequestID, Status: "refused", Effect: "none", Code: "request_id_conflict", Field: "request_id", Recovery: []string{"Read the original receipt; use a new request_id for changed arguments."}}, nil
		}
		if call.Operation != "work_read" {
			t.Errorf("unexpected operation %q", call.Operation)
		}
		read = workReadArgs{}
		if err := json.Unmarshal(call.Args, &read); err != nil {
			return ports.WorkParticipantResponse{}, err
		}
		if read.ItemID != "" {
			return ports.WorkParticipantResponse{RequestID: call.RequestID, Status: "refused", Effect: "none", Code: "invalid_request", Field: "item_id", TargetID: read.ItemID, Recovery: []string{"Omit item_id; use the returned Kind and ID as source_kind/source_id with a new request_id."}, Data: json.RawMessage(`{"tool":"work_read","retry":{"operation":"read_source","source_kind":"result","source_id":"result#原+1"},"new_request_id_required":true}`)}, nil
		}
		return ports.WorkParticipantResponse{RequestID: call.RequestID, ReceiptID: "r", Status: "applied", Effect: "none", Data: json.RawMessage(`{"Sources":[{"Kind":"result","ID":"result#原+1","ItemID":"item#原+1"}],"Version":"version#原+1"}`)}, nil
	})
	result, response := callTool(t, session, "work_read", map[string]any{"request_id": "sources#原+1", "operation": "list_sources"})
	if result.IsError || response.Status != "applied" || read.Operation != "list_sources" || read.ItemID != "" || read.Version != "" || read.Cursor != "" || read.MaxBytes != 0 {
		t.Fatalf("actual HTTP schema blocked or changed source discovery: %+v, %+v", response, read)
	}
	result, response = callTool(t, session, "work_read", map[string]any{"request_id": "body-bad", "operation": "read_source", "source_kind": "result", "source_id": "result#原+1", "item_id": "item#原+1"})
	if !result.IsError || response.Status != "refused" || response.Effect != "none" || response.Field != "item_id" || response.TargetID != "item#原+1" || response.Code != "invalid_request" || !strings.Contains(string(response.Data), "new_request_id_required") {
		t.Fatalf("typed core selector refusal changed across HTTP: %+v", response)
	}
	result, response = callTool(t, session, "work_read", map[string]any{"request_id": "body-corrected", "operation": "read_source", "source_kind": "result", "source_id": "result#原+1"})
	if result.IsError || read.SourceID != "result#原+1" || read.SourceKind != "result" || read.ItemID != "" || read.Version != "" || read.Cursor != "" {
		t.Fatalf("corrected exact source identity changed across HTTP: %+v %+v", response, read)
	}
	result, response = callTool(t, session, "work_cancel", map[string]any{"request_id": "conflict#原+1"})
	if !result.IsError || response.Status != "refused" || response.Effect != "none" || response.Code != "request_id_conflict" || response.Field != "request_id" || len(response.Recovery) == 0 {
		t.Fatalf("known refusal relabelled as lost response: %+v", response)
	}
}

func TestReadSchemaExamplesUseSeparateSelectorAndVersionContracts(t *testing.T) {
	for _, example := range readSchema()["examples"].([]any) {
		raw, err := json.Marshal(example)
		if err != nil || !validSchemaArguments(raw, readSchema()) {
			t.Fatalf("invalid published example: %s %v", raw, err)
		}
		var read workReadArgs
		if err := json.Unmarshal(raw, &read); err != nil {
			t.Fatal(err)
		}
		if read.Version != "" || read.Cursor != "" || read.Operation == "read_source" && (read.ItemID != "" || read.SourceKind == "" || read.SourceID == "") || read.Operation == "list_sources" && (read.ItemID != "" || read.SourceID != "" || read.SourceKind != "") {
			t.Fatalf("published example crosses selector/version contracts: %+v", read)
		}
	}
}
