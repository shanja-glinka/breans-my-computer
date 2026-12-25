package hostworker_test

import (
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workleasev1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/hostworker"
)

// The assistant tools of a local turn reach the work core only through the host's relay. A say presents the preview its attempt applied,
// a tool outside the manifest or a call before the native turn is known never reaches the core, and a start without the relay never spawns.

// A local start runs the assistant tools of its manifest: the provider's preview and say reach the work core, the say presents the
// preview's receipt, and the start ends Completed with the say's action as its final. The Bridge journal and the Orchestrator's dispatch
// and receipts are not touched.
func TestLocalTurnRunsTheAssistantToolsOfItsManifest(t *testing.T) {
	t.Parallel()
	l, j := &link{}, journal(t)
	wiring := newAssistantWiring(t)
	provider := localCLI{cli: &cli{l: l, digest: "d1"}, wiring: wiring, script: []assistantStep{
		{tool: "preview", args: "{\"kind\":\"say\",\"text\":\"hello\"}"},
		{tool: "say", args: "{\"text\":\"hello\"}"},
	}}
	w := workLocalWorker(t, l, j, provider, wiring.factory, wiring.relay)
	term, err := w.RunLocalTurn(t.Context(), localStart(wiring.finals.Final("request#原+1")))
	if err != nil {
		t.Fatal(err)
	}
	if term.EndState != workleasev1.Completed || term.FinalActionKey == nil || term.NativeTurnID != "native#1" {
		t.Fatalf("terminal %+v", term)
	}
	want := workleasev1.ActionKey{WorkID: "work#原+1", ExecutionRequestID: "request#原+1", NativeTurnID: "native#1", CallID: "mcp-2"}
	if *term.FinalActionKey != want {
		t.Fatalf("final key %+v, want %+v", *term.FinalActionKey, want)
	}
	if key, digest := wiring.finals.Final("request#原+1")(); key == nil || digest != renderDigest() {
		t.Fatalf("recorded final key %+v digest %q", key, digest)
	}
	calls := wiring.core.received()
	if len(calls) != 2 || calls[0].Tool != "preview" || calls[0].Preview != nil || calls[1].Tool != "say" || calls[1].Preview == nil {
		t.Fatalf("core calls %+v", calls)
	}
	if term.ObservedUsage == nil || !term.ObservedUsage.Known || *term.ObservedUsage.InputTokens != 7 || *term.ObservedUsage.OutputTokens != 3 {
		t.Fatalf("usage %+v", term.ObservedUsage)
	}
	got := kinds(l)
	if !hasKind(got, "spawn") || hasKind(got, "heartbeat") || hasKind(got, "dispatching") || hasKind(got, "receipt:") {
		t.Fatalf("link calls %v", got)
	}
	if len(j.attempts) != 0 || len(j.receipts) != 0 {
		t.Fatalf("bridge journal written: attempts %v receipts %d", j.attempts, len(j.receipts))
	}
}

// An ask presents the preview of its question as a say does, and the question is the final of the start (IMPL-083 phase 4 Q).
func TestLocalAskPresentsItsPreviewAndIsTheFinal(t *testing.T) {
	t.Parallel()
	l, j := &link{}, journal(t)
	wiring := newAssistantWiring(t)
	provider := localCLI{cli: &cli{l: l, digest: "d1"}, wiring: wiring, script: []assistantStep{
		{tool: "preview", args: "{\"kind\":\"ask\",\"text\":\"which one?\"}"},
		{tool: "ask", args: "{\"text\":\"which one?\"}"},
	}}
	w := workLocalWorker(t, l, j, provider, wiring.factory, wiring.relay)
	term, err := w.RunLocalTurn(t.Context(), localStart(wiring.finals.Final("request#原+1")))
	if err != nil {
		t.Fatal(err)
	}
	want := workleasev1.ActionKey{WorkID: "work#原+1", ExecutionRequestID: "request#原+1", NativeTurnID: "native#1", CallID: "mcp-2"}
	if term.EndState != workleasev1.Completed || term.FinalActionKey == nil || *term.FinalActionKey != want || term.FinalDigest != renderDigest() {
		t.Fatalf("terminal %+v", term)
	}
	if calls := wiring.core.received(); len(calls) != 2 || calls[1].Tool != "ask" || calls[1].Preview == nil {
		t.Fatalf("core calls %+v", calls)
	}
}

// A silent end, a reaction and a handoff close the semantic step in the work core, so the start ends Completed with that action as its final and the
// digest of its request, the one the work core keeps for a final that shows nothing; a NoFinalAction would contradict the core's journal.
func TestLocalTurnEndedSilentlyOrByAReactionIsCompleted(t *testing.T) {
	t.Parallel()
	for _, tool := range []string{"silent", "react", "delegate"} {
		l, j := &link{}, journal(t)
		wiring := newAssistantWiring(t)
		args := "{}"
		switch tool {
		case "react":
			args = "{\"emoji\":\"x\"}"
		case "delegate":
			args = "{\"goal\":\"review it\"}"
		}
		provider := localCLI{cli: &cli{l: l, digest: "d1"}, wiring: wiring, script: []assistantStep{{tool: tool, args: args}}}
		w := workLocalWorker(t, l, j, provider, wiring.factory, wiring.relay)
		term, err := w.RunLocalTurn(t.Context(), localStart(wiring.finals.Final("request#原+1")))
		if err != nil {
			t.Fatal(err)
		}
		want := workleasev1.ActionKey{WorkID: "work#原+1", ExecutionRequestID: "request#原+1", NativeTurnID: "native#1", CallID: "mcp-1"}
		if term.EndState != workleasev1.Completed || term.FinalActionKey == nil || *term.FinalActionKey != want ||
			term.FinalDigest != workleasev1.Digest([]byte("request")) {
			t.Fatalf("%s: terminal %+v", tool, term)
		}
	}
}

// A tool outside the frozen manifest of the attempt is refused before the work core: the callback answers with an error, and nothing is sent.
func TestLocalAssistantToolOutsideTheManifestNeverReachesTheCore(t *testing.T) {
	t.Parallel()
	l, j := &link{}, journal(t)
	wiring := newAssistantWiring(t)
	provider := localCLI{cli: &cli{l: l, digest: "d1"}, wiring: wiring, script: []assistantStep{{tool: "silent", args: "{}"}}}
	w := workLocalWorker(t, l, j, provider, wiring.factory, wiring.relay)
	turn := localStart(nil)
	turn.Request.Manifest.ToolNames = []string{"preview", "say"}
	if _, err := w.RunLocalTurn(t.Context(), turn); err != nil {
		t.Fatal(err)
	}
	if len(wiring.answers) != 1 || wiring.answers[0].Outcome == "applied" {
		t.Fatalf("answers %+v errs %v", wiring.answers, wiring.errs)
	}
	if calls := wiring.core.received(); len(calls) != 0 {
		t.Fatalf("a tool outside the manifest reached the core: %+v", calls)
	}
}

// A call before the provider names its native turn is refused with turn_not_started, and nothing is sent to the work core.
func TestLocalAssistantCallBeforeTheNativeTurnIsRefusedWithoutACall(t *testing.T) {
	t.Parallel()
	l, j := &link{}, journal(t)
	wiring := newAssistantWiring(t)
	provider := localCLI{cli: &cli{l: l, digest: "d1"}, wiring: wiring, script: []assistantStep{{tool: "say", args: "{\"text\":\"hi\"}"}}}
	w := workLocalWorker(t, l, j, provider, wiring.factory, wiring.relay)
	turn := localStart(nil)
	turn.NativeTurn = func() string { return "" }
	if _, err := w.RunLocalTurn(t.Context(), turn); err != nil {
		t.Fatal(err)
	}
	if len(wiring.answers) != 1 || wiring.answers[0].Outcome != "refused" || wiring.answers[0].Reason != "turn_not_started" {
		t.Fatalf("answers %+v errs %v", wiring.answers, wiring.errs)
	}
	if calls := wiring.core.received(); len(calls) != 0 {
		t.Fatalf("a call before the native turn reached the core: %+v", calls)
	}
}

// The host gives a local attempt the identity of its provider turn before the CLI is spawned, records it through the protected writer
// once, and every action of the turn carries it, as does the final key of the terminal (IMPL-083 phase 4 L6).
func TestLocalTurnRecordsItsNativeTurnBeforeTheSpawn(t *testing.T) {
	t.Parallel()
	l, j := &link{}, journal(t)
	wiring := newAssistantWiring(t)
	provider := localCLI{cli: &cli{l: l, digest: "d1"}, wiring: wiring, script: []assistantStep{
		{tool: "preview", args: "{\"kind\":\"say\",\"text\":\"hello\"}"},
		{tool: "say", args: "{\"text\":\"hello\"}"},
	}}
	w := workLocalWorker(t, l, j, provider, wiring.factory, wiring.relay)
	turn := localStart(wiring.finals.Final("request#原+1"))
	var mu sync.Mutex
	var recorded []string
	turn.NativeTurn = func() string {
		mu.Lock()
		defer mu.Unlock()
		if len(recorded) == 0 {
			return ""
		}
		return recorded[len(recorded)-1]
	}
	turn.Running = func(id string) error {
		mu.Lock()
		defer mu.Unlock()
		recorded = append(recorded, id)
		return nil
	}
	term, err := w.RunLocalTurn(t.Context(), turn)
	if err != nil {
		t.Fatal(err)
	}
	if len(recorded) != 1 || !strings.HasPrefix(recorded[0], "turn-") {
		t.Fatalf("recorded native turns %v", recorded)
	}
	calls := wiring.core.received()
	if len(calls) != 2 || calls[0].NativeTurnID != recorded[0] || calls[1].NativeTurnID != recorded[0] {
		t.Fatalf("core calls %+v, native turn %v", calls, recorded)
	}
	if term.EndState != workleasev1.Completed || term.NativeTurnID != recorded[0] || term.FinalActionKey == nil ||
		term.FinalActionKey.NativeTurnID != recorded[0] {
		t.Fatalf("terminal %+v", term)
	}
}

// A local attempt whose turn identity cannot be recorded is not spawned and reaches no work core.
func TestLocalTurnWhoseNativeTurnIsNotRecordedNeverSpawns(t *testing.T) {
	t.Parallel()
	l, j := &link{}, journal(t)
	wiring := newAssistantWiring(t)
	provider := localCLI{cli: &cli{l: l, digest: "d1"}, wiring: wiring, script: []assistantStep{{tool: "say", args: "{\"text\":\"hi\"}"}}}
	w := workLocalWorker(t, l, j, provider, wiring.factory, wiring.relay)
	turn := localStart(nil)
	turn.NativeTurn = func() string { return "" }
	turn.Running = func(string) error { return errors.New("ledger closed") }
	term, err := w.RunLocalTurn(t.Context(), turn)
	if err != nil {
		t.Fatal(err)
	}
	if hasKind(kinds(l), "spawn") || term.EndState == workleasev1.Completed || len(wiring.core.received()) != 0 {
		t.Fatalf("terminal %+v, link calls %v, core calls %+v", term, kinds(l), wiring.core.received())
	}
}

// A reaction goes to the work core as the call of its turn, with the arguments the model gave (IMPL-083 phase 4 R1).
func TestLocalAssistantReactionGoesToTheWorkCore(t *testing.T) {
	t.Parallel()
	l, j := &link{}, journal(t)
	wiring := newAssistantWiring(t)
	provider := localCLI{cli: &cli{l: l, digest: "d1"}, wiring: wiring, script: []assistantStep{{tool: "react", args: "{\"emoji\":\"x\"}"}}}
	w := workLocalWorker(t, l, j, provider, wiring.factory, wiring.relay)
	if _, err := w.RunLocalTurn(t.Context(), localStart(nil)); err != nil {
		t.Fatal(err)
	}
	if len(wiring.answers) != 1 || wiring.answers[0].Reason == "reaction_key_unavailable" {
		t.Fatalf("answers %+v errs %v", wiring.answers, wiring.errs)
	}
	if calls := wiring.core.received(); len(calls) != 1 || calls[0].Tool != "react" || string(calls[0].Arguments) != `{"emoji":"x"}` {
		t.Fatalf("the reaction did not reach the core: %+v", calls)
	}
}

// A start without the relay never reaches the provider: the assistant tools are unavailable and the attempt does not complete.
func TestLocalStartWithoutTheRelayRefusesBeforeTheProvider(t *testing.T) {
	t.Parallel()
	l, j := &link{}, journal(t)
	wiring := newAssistantWiring(t)
	provider := localCLI{cli: &cli{l: l, digest: "d1"}, wiring: wiring}
	var none *hostworker.LocalAssistantActs
	w := workLocalWorker(t, l, j, provider, wiring.factory, none)
	term, err := w.RunLocalTurn(t.Context(), localStart(nil))
	if err != nil {
		t.Fatal(err)
	}
	if term.EndState == workleasev1.Completed {
		t.Fatalf("terminal %+v", term)
	}
	if hasKind(kinds(l), "spawn") {
		t.Fatalf("the provider was spawned without the relay: %v", kinds(l))
	}
}

// A turn whose provider ends without a final action ends NoFinalAction under the turn identity the host recorded, so the work core settles
// the attempt instead of holding its slot (IMPL-083 phase 4 L8).
func TestLocalTurnWithoutAFinalEndsNoFinalAction(t *testing.T) {
	t.Parallel()
	l, j := &link{}, journal(t)
	wiring := newAssistantWiring(t)
	provider := localCLI{cli: &cli{l: l, digest: "d1"}, wiring: wiring, script: []assistantStep{
		{tool: "preview", args: "{\"kind\":\"say\",\"text\":\"hello\"}"},
	}}
	w := workLocalWorker(t, l, j, provider, wiring.factory, wiring.relay)
	term, err := w.RunLocalTurn(t.Context(), localStart(wiring.finals.Final("request#原+1")))
	if err != nil {
		t.Fatal(err)
	}
	if term.EndState != workleasev1.NoFinalAction || term.NativeTurnID != "native#1" || term.FinalActionKey != nil || term.Validate() != nil {
		t.Fatalf("terminal %+v", term)
	}
}

// A turn one of whose actions lost the core's answer may have a final the host does not know: it stays OutcomeUnknown.
func TestLocalTurnWithALostActionAnswerStaysUnknown(t *testing.T) {
	t.Parallel()
	l, j := &link{}, journal(t)
	wiring := newAssistantWiring(t)
	wiring.core.lost = "say"
	provider := localCLI{cli: &cli{l: l, digest: "d1"}, wiring: wiring, script: []assistantStep{
		{tool: "preview", args: "{\"kind\":\"say\",\"text\":\"hello\"}"},
		{tool: "say", args: "{\"text\":\"hello\"}"},
	}}
	w := workLocalWorker(t, l, j, provider, wiring.factory, wiring.relay)
	term, err := w.RunLocalTurn(t.Context(), localStart(wiring.finals.Final("request#原+1")))
	if err != nil {
		t.Fatal(err)
	}
	if term.EndState != workleasev1.OutcomeUnknown || term.FinalActionKey != nil {
		t.Fatalf("terminal %+v", term)
	}
}
