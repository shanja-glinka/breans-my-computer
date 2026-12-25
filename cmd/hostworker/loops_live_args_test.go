//go:build livecodex || liveclaude

package main

import (
	"encoding/json"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/loopv1"
)

// liveInputArgs builds the arguments Orchestrator's claim hands a Tools input: the complete frozen catalogue of the text profile with
// its digest, the basis on both copies, the host command ID equal to the input ID and a positive permit fence.
func liveInputArgs(id string, seq int64, text, prompt, executor, model string) loopv1.InputArgs {
	m := loopv1.Manifest{
		SystemPrompt: prompt, Executor: executor, Model: model, BehaviorVersion: 1, BehaviorDigest: "sha256:live",
		Catalog: "catalogue-live", ToolProfile: loopv1.ToolProfileText,
	}
	for _, name := range loopv1.RequiredTools(m.ToolProfile) {
		m.Tools = append(m.Tools, loopv1.ManifestTool{Name: name, Description: name, SchemaVersion: "1", InputSchema: json.RawMessage(`{"type":"object"}`)})
	}
	digest, err := m.ComputeDigest()
	if err != nil {
		panic(err)
	}
	m.Digest = digest
	basis := &loopv1.Basis{}
	return loopv1.InputArgs{
		StrictOrder: true,
		SessionKey:  "live1", ConversationID: "conv", AgentID: "agent", AgentName: "Сорока",
		Manifest:  m,
		Input:     loopv1.Input{CommandID: id, Kind: loopv1.KindMessage, Seq: seq, Text: text, Basis: basis},
		ExpiresAt: time.Now().Add(5 * time.Minute),
		Basis:     basis, HostCommandID: id, Fence: 1,
	}
}

// liveWrite answers a write of the live checks the way Orchestrator's barrier does for a live permit: it confirms every basis check,
// allows every other operation and records every outcome.
func liveWrite(req loopv1.WriteRequest) (loopv1.WriteResponse, error) {
	if err := req.Validate(); err != nil {
		return loopv1.WriteResponse{}, err
	}
	res := loopv1.WriteResponse{Header: wire.V1(), WriteNo: req.WriteNo, Nonce: req.Nonce}
	if req.Operation == loopv1.WriteBasisCheck {
		// A basis check grants no window and carries no TTL (WriteCurrent).
		res.Verdict = loopv1.WriteCurrent
		return res, nil
	}
	if req.Outcome != "" {
		res.Verdict, res.Outcome = loopv1.WriteRecorded, req.Outcome
		return res, nil
	}
	res.Verdict, res.TTLMs = loopv1.WriteAllowed, loopv1.MaxWriteTTLMs
	return res, nil
}
