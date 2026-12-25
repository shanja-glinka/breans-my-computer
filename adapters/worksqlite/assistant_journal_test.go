package worksqlite_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/app/workids"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workleasev1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/worksqlite"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/workruntime"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

type assistantFixture struct {
	dir   string
	store *worksqlite.Store
	grant workleasev1.RouteGrant
}

func openAssistantFixture(t *testing.T) *assistantFixture {
	t.Helper()
	return openAssistantFixtureWithWork(t, sampleWork())
}

func openAssistantFixtureWithWork(t *testing.T, config work.Work) *assistantFixture {
	t.Helper()
	f := &assistantFixture{dir: dataDir(t), grant: assistantGrant()}
	f.store = openStore(t, f.dir)
	t.Cleanup(func() { closeStore(t, f.store) })
	_, _, err := f.store.Apply(t.Context(), workID, "register", "register", func(st work.State) (work.State, []work.Event, []work.Outgoing, error) {
		return st.RegisterWork(work.RegisterWorkInput{CommandRef: "register", Origin: threadcore.OriginSystem, Work: config})
	})
	if err != nil {
		t.Fatal(err)
	}
	if config.Coop {
		if err := f.store.SetCoop(t.Context(), workID); err != nil {
			t.Fatal(err)
		}
	}
	if config.Handoff {
		if err := f.store.SetHandoff(t.Context(), workID); err != nil {
			t.Fatal(err)
		}
	}
	if err := f.store.SetContainerID(t.Context(), workID, f.grant.Scope.ContainerID); err != nil {
		t.Fatal(err)
	}
	if err := f.store.SaveAssistantGrant(t.Context(), f.grant); err != nil {
		t.Fatal(err)
	}
	return f
}

func assistantGrant() workleasev1.RouteGrant {
	return workleasev1.RouteGrant{
		Scope: workleasev1.WorkScope{OwnerID: "owner", WorkID: workID, ContainerID: "container", ConversationID: "conversation", BindingEpoch: 1, RouteEpoch: 1},
		Route: workleasev1.RouteLocal, FirstCounter: 1, LastCounter: 4, Proof: "test-signed-grant",
	}
}

// assistantMessage builds the typed v4 input with the command it arrived with, the form Core delivers (IMPL-083 F4-A №5).
func assistantMessage(grant workleasev1.RouteGrant, seq int64) (workbridgev1.WorkInput, *workstate.SiteCommand) {
	id := fmt.Sprintf("command-%d", seq)
	args := json.RawMessage(fmt.Sprintf(`{"text":"question %d"}`, seq))
	dispatch, err := workbridgev1.Command{CommandID: id, WorkID: workID, Op: workbridgev1.OpAcceptMessage, Args: args}.DispatchDigest()
	if err != nil {
		panic(err)
	}
	input := workbridgev1.WorkInput{
		Header: wire.V1(), Scope: grant.Scope, ItemID: workids.ItemID("site:" + id), CommandID: id,
		Origin: workleasev1.InputOrigin{
			InputID: fmt.Sprintf("input-%d", seq), SourceKind: workleasev1.OwnerMessage,
			SourceMessageID: fmt.Sprintf("source-%d", seq), OriginalAuthor: grant.Scope.OwnerID, OwnerID: grant.Scope.OwnerID, WorkSeq: seq, RightGeneration: 1,
		},
		WorkContractVersion: workbridgev1.WorkCommandVersion, DispatchDigest: dispatch,
	}
	if input.Digest, err = input.InputDigest(); err != nil {
		panic(err)
	}
	return input, &workstate.SiteCommand{
		WorkID: workID, CommandID: id, Op: workbridgev1.OpAcceptMessage, Args: args, DeliveryCount: 1,
	}
}

// rebindAssistantCommand recomputes the dispatch and input digests of a typed input after its command changed.
func rebindAssistantCommand(t *testing.T, input *workbridgev1.WorkInput, command *workstate.SiteCommand) {
	t.Helper()
	dispatch, err := workbridgev1.Command{CommandID: command.CommandID, WorkID: command.WorkID, Op: command.Op, Args: command.Args}.DispatchDigest()
	if err != nil {
		t.Fatal(err)
	}
	input.DispatchDigest = dispatch
	resealAssistantInput(t, input)
}

// resealAssistantInput recomputes the input digest of a typed input after one of its fields changed.
func resealAssistantInput(t *testing.T, input *workbridgev1.WorkInput) {
	t.Helper()
	digest, err := input.InputDigest()
	if err != nil {
		t.Fatal(err)
	}
	input.Digest = digest
}

// sameInputAck reports whether an ack advances exactly this input. A gap tombstone is untyped, so WorkInputAck.Matches does not apply to it.
func sameInputAck(ack workbridgev1.WorkInputAck, input workbridgev1.WorkInput) bool {
	return ack.Scope == input.Scope && ack.InputID == input.Origin.InputID && ack.WorkSeq == input.Origin.WorkSeq && ack.Digest == input.Digest
}

func (f *assistantFixture) accept(t *testing.T, seq int64) workbridgev1.WorkInput {
	t.Helper()
	input, command := assistantMessage(f.grant, seq)
	ack, answer, err := workruntime.NewAssistantIntake(f.store, testClock()).Apply(t.Context(), input, command)
	if err != nil || !ack.Matches(input) || answer.Outcome != workstate.AckAccepted {
		t.Fatalf("accept %d: %+v %+v %v", seq, ack, answer, err)
	}
	return input
}

func (f *assistantFixture) reopen(t *testing.T) {
	t.Helper()
	closeStore(t, f.store)
	f.store = openStore(t, f.dir)
}

func TestAssistantInputGapsAndReopenPreserveExactReplay(t *testing.T) {
	f := openAssistantFixture(t)
	second, command := assistantMessage(f.grant, 2)
	intake := func() *workruntime.AssistantIntake { return workruntime.NewAssistantIntake(f.store, testClock()) }
	if _, _, err := intake().Apply(t.Context(), second, command); !errors.Is(err, worksqlite.ErrAssistantOrder) {
		t.Fatalf("sequence 2 without sequence 1: %v", err)
	}
	gap, _ := assistantMessage(f.grant, 1)
	gap.ItemID, gap.CommandID = "", ""
	gap.WorkContractVersion, gap.DispatchDigest = 0, ""
	gap.Gap = &workbridgev1.InputGap{Reason: workbridgev1.GapRevoked, OperationID: "revoke-1", ProofDigest: workleasev1.Digest([]byte("revoke-1"))}
	if ack, err := f.store.ApplyWorkInput(t.Context(), gap); err != nil || !sameInputAck(ack, gap) {
		t.Fatalf("gap tombstone: %+v %v", ack, err)
	}
	f.accept(t, 2)
	f.reopen(t)
	ack, answer, err := intake().Apply(t.Context(), second, command)
	if err != nil || !ack.Matches(second) || answer.Outcome != workstate.AckAlreadyAccepted {
		t.Fatalf("restart replay: %+v %+v %v", ack, answer, err)
	}
	command.Args = json.RawMessage(`{"text":"changed"}`)
	rebindAssistantCommand(t, &second, command)
	if _, _, err := intake().Apply(t.Context(), second, command); !errors.Is(err, worksqlite.ErrAssistantConflict) {
		t.Fatalf("changed command at existing position: %v", err)
	}
	state, err := f.store.Load(t.Context(), workID)
	if err != nil || len(state.Items) != 1 || len(state.Messages) != 1 || state.Items[0].ID != second.ItemID {
		t.Fatalf("expected one durable root: %+v %v", state.Items, err)
	}
}

func (f *assistantFixture) reserve(t *testing.T, input workbridgev1.WorkInput) workleasev1.StartRequest {
	t.Helper()
	id, err := workleasev1.ExecutionID(workID, f.grant.Scope.RouteEpoch, f.grant.Route, input.Origin.WorkSeq)
	if err != nil {
		t.Fatal(err)
	}
	participant := workleasev1.ParticipantGrant{
		ParticipantID: "p1", AgentID: "agent-1", AgentPolicyGeneration: 1,
		RoleRevision: "role-1", Executor: "codex", Model: "codex-model", Effort: "medium",
	}
	manifest := workleasev1.ManifestV1{
		Header: wire.V1(), Scope: f.grant.Scope, Participant: participant,
		ProtocolRevision: "protocol-1", ToolRevision: "tool-1", BehaviorRevision: "behavior-1", ProfileRevision: "profile-1",
		RoleInstructions: "role", Character: "character", ToolNames: []string{},
	}
	if manifest.Participant.ManifestDigest, err = manifest.ManifestDigest(); err != nil {
		t.Fatal(err)
	}
	payload := workleasev1.LocalInput{Text: "question " + input.Origin.InputID}
	if payload.Digest, err = payload.InputDigest(); err != nil {
		t.Fatal(err)
	}
	attempt := workleasev1.Attempt{Scope: f.grant.Scope, LeaseID: "lease-1", ExecutionRequestID: id, RequestDigest: input.Digest}
	req := workleasev1.StartRequest{
		Header: wire.V1(), Grant: f.grant, Attempt: attempt,
		TurnID: "turn-" + input.Origin.InputID, ItemID: input.ItemID, InputID: input.Origin.InputID, WorkSeq: input.Origin.WorkSeq,
		Participant: manifest.Participant,
		Context: workleasev1.ContextKey{
			WorkID: workID, ItemID: input.ItemID, ParticipantID: "p1", PrincipalID: "login",
			WorkspaceID: "workspace", Class: workleasev1.OwnerDialogue, ManifestDigest: manifest.Participant.ManifestDigest,
		},
		TokenCap: 500, ResourceIDs: []string{},
		LocalVersion: workleasev1.LocalInputVersion, Payload: &payload, Manifest: &manifest,
	}
	if req.RequestDigest, err = req.StartDigest(); err != nil {
		t.Fatal(err)
	}
	if err := req.ValidateForLocalVersion(workleasev1.LocalInputVersion); err != nil {
		t.Fatal(err)
	}
	if err := workruntime.NewAssistantDispatch(f.store, nil).Reserve(t.Context(), req, testClock().Now().UnixMilli()); err != nil {
		t.Fatal(err)
	}
	return req
}

func (f *assistantFixture) observeRunning(t *testing.T, req workleasev1.StartRequest) workleasev1.LocalState {
	t.Helper()
	state := workleasev1.LocalState{
		Header: wire.V1(), Attempt: req.Attempt, Version: 2, Stage: workleasev1.Running,
		Intent: &workleasev1.WriteIntent{
			InputID: req.InputID, OperationID: "native-start", WriterGeneration: 1,
			Deadline: testClock().Now().Add(time.Minute), Digest: req.RequestDigest,
		},
	}
	if err := f.store.ObserveAssistantState(t.Context(), req.Attempt, state, "native-turn"); err != nil {
		t.Fatal(err)
	}
	return state
}

func TestAssistantStartJournalRejectsLegacyAndReplaysOriginalAfterReopen(t *testing.T) {
	f := openAssistantFixture(t)
	req := f.reserve(t, f.accept(t, 1))
	f.reopen(t)
	got, version, pending, err := f.store.ReadAssistantStart(t.Context(), req.ExecutionRequestID)
	if err != nil || !pending || version != 0 || got.ExecutionRequestID != req.ExecutionRequestID || got.RequestDigest != req.RequestDigest {
		t.Fatalf("reopened start: %+v %v %v %v", got, version, pending, err)
	}
	out, err := f.store.Pending(t.Context(), 10)
	if err != nil || len(out) != 0 {
		t.Fatalf("local start also entered Bridge outbox: %+v %v", out, err)
	}
	_, err = workruntime.NewRecordResult(f.store).Execute(t.Context(), workruntime.ResultRequest{
		WorkID: workID,
		Report: workstate.ExecutionReport{ExecutionRequestID: req.ExecutionRequestID, Status: workstate.ExecutionSucceeded, Result: `{"action":"submit","text":"stdout"}`},
	})
	if !errors.Is(err, workruntime.ErrAssistantLocalResult) {
		t.Fatalf("legacy result for local route: %v", err)
	}
	conflict := req
	conflict.TokenCap++
	if conflict.RequestDigest, err = conflict.StartDigest(); err != nil {
		t.Fatal(err)
	}
	if err := workruntime.NewAssistantDispatch(f.store, nil).Reserve(t.Context(), conflict, 0); !errors.Is(err, worksqlite.ErrAssistantConflict) {
		t.Fatalf("changed Start reused key: %v", err)
	}
	broker := f.observeRunning(t, req)
	broker.Version++
	broker.Stage, broker.Intent = workleasev1.Accepted, nil
	if err := f.store.ObserveAssistantState(t.Context(), req.Attempt, broker, ""); !errors.Is(err, worksqlite.ErrAssistantConflict) {
		t.Fatalf("accepted after running: %v", err)
	}
}

func TestAssistantStopAndStartReserveSerialize(t *testing.T) {
	f := openAssistantFixture(t)
	req := f.reserve(t, f.accept(t, 1))
	var wg sync.WaitGroup
	wg.Go(func() {
		_, _, err := f.store.Apply(t.Context(), workID, "stop", "stop", func(st work.State) (work.State, []work.Event, []work.Outgoing, error) {
			return st.StopWork(work.StopWorkInput{CommandRef: "stop", Origin: threadcore.OriginHuman, ActorID: "owner"})
		})
		if err != nil {
			t.Error(err)
		}
	})
	wg.Go(func() {
		if err := workruntime.NewAssistantDispatch(f.store, nil).Reserve(t.Context(), req, 0); err != nil {
			t.Error(err)
		}
	})
	wg.Wait()
	f.reopen(t)
	_, _, pending, err := f.store.ReadAssistantStart(t.Context(), req.ExecutionRequestID)
	if err != nil || pending {
		t.Fatalf("stop left old Start runnable: %v %v", pending, err)
	}
	intent, err := f.store.ReadAssistantFence(t.Context(), workID, "")
	if err != nil || intent.Epoch != 1 || intent.OperationID == "" {
		t.Fatalf("stop lost durable fences: %+v %v", intent, err)
	}
	if _, err := f.store.ReadAssistantFence(t.Context(), workID, req.ExecutionRequestID); err != nil {
		t.Fatalf("missing attempt cancel: %v", err)
	}
}

func TestAssistantMigrationFrom63And64KeepsBridgeOutbox(t *testing.T) {
	for _, version := range []int{63, 64} {
		t.Run(fmt.Sprint(version), func(t *testing.T) {
			dir := dataDir(t)
			store := openStore(t, dir)
			if _, _, err := store.Apply(t.Context(), workID, "legacy", "legacy", fixedTransition(sampleState(), sampleEvents(), sampleOutgoing())); err != nil {
				t.Fatal(err)
			}
			closeStore(t, store)
			path := filepath.Join(dir, "work.db")
			db, err := sql.Open("sqlite3", path)
			if err != nil {
				t.Fatal(err)
			}
			dropAssistantTables(t, db)
			if _, err := db.Exec("DROP TABLE IF EXISTS journal_epoch; DROP TABLE IF EXISTS publication_provenance_floor; DROP TABLE IF EXISTS publication_provenance; ALTER TABLE role_tool_calls DROP COLUMN peer"); err != nil {
				t.Fatal(err)
			}
			if version == 63 {
				if _, err := db.Exec("ALTER TABLE outbox DROP COLUMN accepted; PRAGMA user_version=63;"); err != nil {
					t.Fatal(err)
				}
			} else if _, err := db.Exec("UPDATE outbox SET accepted=1 WHERE id=(SELECT MIN(id) FROM outbox); PRAGMA user_version=64;"); err != nil {
				t.Fatal(err)
			}
			if err := db.Close(); err != nil {
				t.Fatal(err)
			}
			store = openStore(t, dir)
			defer closeStore(t, store)
			out, err := store.Pending(t.Context(), 10)
			if err != nil || len(out) != len(sampleOutgoing()) || len(out) == 0 {
				t.Fatalf("changed Bridge outbox on upgrade from %d: %+v %v", version, out, err)
			}
			wantAccepted := int64(version - 63)
			if countRows(t, dir, "SELECT count(*) FROM outbox WHERE accepted = 1") != wantAccepted {
				t.Fatal("lost the W3 acceptance marker")
			}
			if schemaVersionOf(t, path) != newestVersion || schemaVersionOf(t, fmt.Sprintf("%s.v%d.bak", path, version)) != version {
				t.Fatal("wrong new schema or original backup version")
			}
		})
	}
}

func TestAssistantTypedTerminalWithoutFinalNeverAppliesOutput(t *testing.T) {
	f := openAssistantFixture(t)
	input := f.accept(t, 1)
	req := f.reserve(t, input)
	running := f.observeRunning(t, req)
	report := workleasev1.LocalState{
		Header: wire.V1(), Attempt: req.Attempt, Version: running.Version + 1, Stage: workleasev1.Terminal,
		Terminal: &workleasev1.LocalTerminalV1{
			Header: wire.V1(), ExecutionRequestID: req.ExecutionRequestID, NativeTurnID: "native-turn",
			ReportRevision: 1, EndState: workleasev1.NoFinalAction, ObservedUsage: &workleasev1.Usage{},
		},
	}
	if err := f.store.ObserveAssistantState(t.Context(), req.Attempt, report, ""); err != nil {
		t.Fatal(err)
	}
	f.reopen(t)
	if err := f.store.ObserveAssistantState(t.Context(), req.Attempt, report, ""); err != nil {
		t.Fatal(err)
	}
	state, err := f.store.Load(t.Context(), workID)
	if err != nil {
		t.Fatal(err)
	}
	if len(state.Attempts) != 1 || state.Attempts[0].Outcome != work.OutcomeFailed || state.Attempts[0].Result != nil ||
		state.Attempts[0].FailureReason != string(workleasev1.NoFinalAction) {
		t.Fatalf("typed terminal applied a semantic result: %+v", state.Attempts)
	}
	if countRows(t, f.dir, "SELECT count(*) FROM assistant_publications") != 0 {
		t.Fatal("terminal without final staged a public result")
	}
}

type assistantBrokerFixture struct {
	attempt  workleasev1.Attempt
	observed workruntime.AssistantBrokerState
	offers   int
	statuses int
}

func (b *assistantBrokerFixture) Start(_ context.Context, req workleasev1.StartRequest) (workruntime.AssistantBrokerState, error) {
	if req.Validate() != nil || req.Attempt != b.attempt {
		return workruntime.AssistantBrokerState{}, workleasev1.ErrInvalid
	}
	b.offers++
	if b.offers == 1 {
		return workruntime.AssistantBrokerState{}, context.DeadlineExceeded
	}
	return b.observed, nil
}

func (b *assistantBrokerFixture) Status(_ context.Context, req workleasev1.StatusRequest) (workruntime.AssistantBrokerState, error) {
	if req.Attempt != b.attempt {
		return workruntime.AssistantBrokerState{}, workleasev1.ErrInvalid
	}
	b.statuses++
	return b.observed, nil
}

func (b *assistantBrokerFixture) WaitChanges(_ context.Context, _ workleasev1.WaitChangesRequest) (workruntime.AssistantBrokerState, error) {
	return workruntime.AssistantBrokerState{}, errors.New("unexpected WaitChanges")
}

func TestAssistantDispatchLostStartAckUsesTheSameOfferAfterReopen(t *testing.T) {
	f := openAssistantFixture(t)
	req := f.reserve(t, f.accept(t, 1))
	broker := &assistantBrokerFixture{
		attempt: req.Attempt, observed: workruntime.AssistantBrokerState{
			State: workleasev1.LocalState{Header: wire.V1(), Attempt: req.Attempt, LocalVersion: workleasev1.LocalInputVersion, Version: 1, Stage: workleasev1.Accepted},
		},
	}
	dispatch := func() *workruntime.AssistantDispatch { return workruntime.NewAssistantDispatch(f.store, broker) }
	if err := dispatch().Deliver(t.Context(), req.ExecutionRequestID); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("lost Start ACK: %v", err)
	}
	f.reopen(t)
	if err := dispatch().Deliver(t.Context(), req.ExecutionRequestID); err != nil {
		t.Fatalf("replayed delivery: %v", err)
	}
	f.reopen(t)
	if err := dispatch().Deliver(t.Context(), req.ExecutionRequestID); err != nil {
		t.Fatalf("accepted delivery did not reconcile: %v", err)
	}
	if broker.offers != 2 || broker.statuses != 1 {
		t.Fatalf("expected two exact offers, then one Status: %+v", broker)
	}
}
