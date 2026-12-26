package workruntime

import (
	"errors"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// The owner is asked once about a Telegram write the turn of the representative was cut off at: by the question of the receipts when nobody has
// judged the attempt, and not at all when the owner has already judged it among the interrupted tasks.
func TestTheOwnerIsAskedOnceAboutACutOffTelegramWrite(t *testing.T) {
	for name, judged := range map[string]bool{"asked in the conversation": false, "judged among the interrupted": true} {
		t.Run(name, func(t *testing.T) {
			rig := newOutcomeRig(t)
			grant := rig.authorize(t, "k-1")
			st := rig.state(t)
			st.Items[0].Generation, st.Attempts[0].Generation = 1, 1
			st.Work.Limits.MaxAttempts = 3
			execution := telegramGateBinding().Ref.ExecutionRequestID
			cut, _, _, err := st.FailAttempt(work.FailAttemptInput{
				CommandRef: "cut", Origin: threadcore.OriginSystem, ExecutionRequestID: execution, Outcome: work.OutcomeFailed, Reason: "timeout",
				Evidence: &work.Evidence{RunEnded: true, UnfinishedAction: work.ExternalTelegram},
			})
			if err != nil {
				t.Fatal(err)
			}
			if judged {
				if cut, _, _, err = cut.Reconcile(work.ReconcileInput{
					CommandRef: "word", Origin: threadcore.OriginHuman, ItemID: "assignment", ExecutionRequestID: execution, ActorID: cut.Work.OwnerID, Finding: work.FindingHappened,
				}); err != nil {
					t.Fatal(err)
				}
			}
			rig.store.state = cut
			rig.clock.now = rig.clock.now.Add(telegramHoldWindow)
			if err := rig.report(t, grant, TelegramStatusUnknown); err != nil {
				t.Fatal(err)
			}
			rig.sweep(t)
			st = rig.state(t)
			if judged {
				if len(st.Questions) != 0 || rig.outcomeCalls(t, telegramOutcomeConfirmedByOwner) != 1 {
					t.Fatalf("the owner is asked again: %+v", st.Questions)
				}
				return
			}
			if len(st.Questions) != 1 || st.Items[0].WaitReason != work.WaitQuestion {
				t.Fatalf("questions %+v, task %+v", st.Questions, st.Items[0])
			}
		})
	}
}

type runsStub struct {
	facts []work.RunFact
	err   error
}

func (r runsStub) RunsOf(string, int) ([]work.RunFact, error) { return r.facts, r.err }

// A journal that cannot be read is no list, which the turn is not told about; an empty journal is told as such.
func TestTheRunsOfAWorkAreNoConditionOfATurn(t *testing.T) {
	if got := runFacts(runsStub{err: errors.New("no disk")}, "w"); got != nil {
		t.Fatalf("a broken journal gave %+v", got)
	}
	if got := runFacts(nil, "w"); got != nil {
		t.Fatalf("no journal gave %+v", got)
	}
	if got := runFacts(runsStub{facts: []work.RunFact{}}, "w"); got == nil {
		t.Fatal("an empty journal became an unknown one")
	}
}

// Only the native tool of the representative takes return_part; the grounds a model left empty are no grounds.
func TestReturnPartBelongsToTheRepresentative(t *testing.T) {
	act, err := parseSkillAction(`{"action":"return_part","itemId":"p","reason":"x","criterion":2,"ownerQuote":{"messageId":"","text":""}}`)
	if err != nil || act.Criterion != 2 || act.OwnerQuote != nil {
		t.Fatalf("%+v, %v", act, err)
	}
	for _, kind := range []string{"", work.SchemaKindV1, work.SchemaKindV2, work.SchemaKindV3} {
		if err := allowedByNativeSchema(kind, true, act); err != nil {
			t.Errorf("%q refuses the representative: %v", kind, err)
		}
		if err := allowedByNativeSchema(kind, false, act); err == nil {
			t.Errorf("%q takes a return of an executor", kind)
		}
	}
	if err := allowedByNativeSchema(work.SchemaKindAmbient1, true, act); err == nil {
		t.Error("the ambient returns a part")
	}
	if _, err := parseSkillAction(`{"action":"return_part","itemId":"p","reason":"x","criterion":-1}`); err == nil {
		t.Error("a negative criterion is taken")
	}
	if other, err := parseSkillAction(`{"action":"submit","text":"x","criterion":1,"ownerQuote":{"messageId":"m","text":"t"}}`); err != nil || other.Criterion != 0 || other.OwnerQuote != nil || other.Action != workbridgev1.ActionSubmit {
		t.Errorf("the grounds stayed with another action: %+v, %v", other, err)
	}
}
