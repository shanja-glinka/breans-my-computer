package workruntime

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workleasev1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
)

type selectLeases struct {
	lease workleasev1.Lease
	err   error
}

func (s selectLeases) Lease(context.Context, workleasev1.WorkScope) (workleasev1.Lease, error) {
	return s.lease, s.err
}

type selectJournal struct {
	grants []workleasev1.RouteGrant
	used   int64
	starts []workleasev1.StartRequest
}

func (j *selectJournal) SaveAssistantGrant(_ context.Context, g workleasev1.RouteGrant) error {
	j.grants = append(j.grants, g)
	return nil
}

func (j *selectJournal) AssistantStartsOfLease(context.Context, string) (int64, error) {
	return j.used, nil
}
func (j *selectJournal) AssistantStopEpoch(context.Context, string) (int64, error) { return 0, nil }

func (j *selectJournal) ReserveAssistantStart(_ context.Context, req workleasev1.StartRequest, _ workstate.Transition) error {
	j.starts = append(j.starts, req)
	return nil
}

func (j *selectJournal) ReadAssistantStart(context.Context, string) (start workleasev1.StartRequest, epoch int64, pending bool, err error) {
	return workleasev1.StartRequest{}, 0, false, errors.New("unused")
}

func (j *selectJournal) ObserveAssistantState(context.Context, workleasev1.Attempt, workleasev1.LocalState, string) error {
	return errors.New("unused")
}

func selectLease(t *testing.T, participants int) workleasev1.Lease {
	t.Helper()
	scope := workleasev1.WorkScope{OwnerID: "owner", WorkID: "work-1", ContainerID: "container", ConversationID: "conv", BindingEpoch: 1, RouteEpoch: 2}
	l := workleasev1.Lease{
		LeaseID: "lease-1", ProducerSlotID: "slot", Grant: workleasev1.RouteGrant{Scope: scope, Route: workleasev1.RouteLocal, FirstCounter: 5, LastCounter: 8, Proof: "p"},
		Host:   workleasev1.HostScope{HostID: "h", PrincipalID: "principal"},
		Budget: workleasev1.Budget{Turns: 4, Parallel: 2, Tokens: 400, TokensPerTurn: 100},
	}
	for i := range participants {
		m := workleasev1.ManifestV1{
			Header: wire.V1(), Scope: scope, ProtocolRevision: "p", ToolRevision: "t", BehaviorRevision: "b", ProfileRevision: "f",
			RoleInstructions: "Answer the owner.", ToolNames: []string{"say"},
			Participant: workleasev1.ParticipantGrant{ParticipantID: "rep" + string(rune('a'+i)), AgentID: "agent", AgentPolicyGeneration: 1, RoleRevision: "r", Executor: "codex", Model: "m", Effort: "medium"},
		}
		d, err := m.ManifestDigest()
		if err != nil {
			t.Fatal(err)
		}
		m.Participant.ManifestDigest = d
		l.Participants, l.Manifests = append(l.Participants, m.Participant), append(l.Manifests, m)
	}
	return l
}

func selectCommand(t *testing.T, text string) (workbridgev1.WorkInput, workstate.SiteCommand) {
	t.Helper()
	args, err := json.Marshal(workbridgev1.AcceptMessageArgs{Text: text})
	if err != nil {
		t.Fatal(err)
	}
	c := workstate.SiteCommand{CommandID: "cmd-1", WorkID: "work-1", Op: workbridgev1.OpAcceptMessage, Args: args}
	in := workbridgev1.WorkInput{Origin: workleasev1.InputOrigin{InputID: "cmd-1", SourceKind: workleasev1.OwnerMessage, OwnerID: "owner", WorkSeq: 3, RightGeneration: 1}}
	return in, c
}

func TestAssistantSelectorReservesOneLocalStart(t *testing.T) {
	l := selectLease(t, 1)
	j := &selectJournal{used: 1}
	s := NewAssistantSelector(selectLeases{lease: l}, j, NewAssistantDispatch(j, nil), func() (string, error) { return "turn-1", nil }, assistantTestClock{})
	in, c := selectCommand(t, "Hello")
	in.Scope = l.Grant.Scope
	if _, _, err := ownerMessageOf(c); err != nil {
		t.Fatal(err)
	}
	_, item, err := ownerMessageOf(c)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.RouteOwnerInput(t.Context(), in, c); err != nil {
		t.Fatal(err)
	}
	if len(j.starts) != 1 || len(j.grants) != 1 {
		t.Fatalf("starts %d grants %d, want one of each", len(j.starts), len(j.grants))
	}
	req := j.starts[0]
	want, _ := workleasev1.ExecutionID("work-1", 2, workleasev1.RouteLocal, 6)
	if req.ExecutionRequestID != want || req.ItemID != item || req.WorkSeq != 3 || req.Payload.Text != "Hello" ||
		req.Manifest == nil || req.Manifest.Participant != l.Participants[0] || req.ValidateForLocalVersion(workleasev1.LocalInputVersion) != nil {
		t.Fatalf("start %+v", req)
	}
}

func TestAssistantSelectorRefusesWithoutOneParticipantOrTurns(t *testing.T) {
	in, c := selectCommand(t, "Hello")
	if _, _, err := ownerMessageOf(c); err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct {
		lease workleasev1.Lease
		used  int64
	}{
		"two participants": {selectLease(t, 2), 0},
		"turns used up":    {selectLease(t, 1), 4},
	} {
		j := &selectJournal{used: tc.used}
		s := NewAssistantSelector(selectLeases{lease: tc.lease}, j, NewAssistantDispatch(j, nil), func() (string, error) { return "turn", nil }, assistantTestClock{})
		in.Scope = tc.lease.Grant.Scope
		if err := s.RouteOwnerInput(t.Context(), in, c); !errors.Is(err, ErrAssistantNoRoute) || len(j.starts) != 0 {
			t.Fatalf("%s: %v, starts %d; want a refusal and no start", name, err, len(j.starts))
		}
	}
}

func TestAssistantSelectorRefusesALeaseOfAnotherScope(t *testing.T) {
	l := selectLease(t, 1)
	j := &selectJournal{}
	s := NewAssistantSelector(selectLeases{lease: l}, j, NewAssistantDispatch(j, nil), func() (string, error) { return "turn", nil }, assistantTestClock{})
	other := l.Grant.Scope
	other.RouteEpoch++
	if err := s.EnsureScope(t.Context(), other); !errors.Is(err, workleasev1.ErrInvalid) || len(j.grants) != 0 {
		t.Fatalf("foreign lease: %v, grants %d", err, len(j.grants))
	}
}
