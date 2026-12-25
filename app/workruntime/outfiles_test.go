package workruntime

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

const (
	outFileA = "20000000-0000-4000-8000-00000000000a"
	outFileB = "20000000-0000-4000-8000-00000000000b"
)

func hostFile(id string) workbridgev1.ActionFile {
	return workbridgev1.ActionFile{FileID: id, Name: "report.txt", ContentType: "text/plain", Bytes: 7, SHA256: strings.Repeat("ab", 32)}
}

func filesJSON(t *testing.T, a workbridgev1.Action) string {
	t.Helper()
	raw, err := json.Marshal(a)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// A route that returns the action as JSON has no files in its strict schema: an output that carries them is invalid, so an agent
// cannot announce bytes through it. The native route accepts them only in the host form.
func TestFilesAreAcceptedOnlyOnTheNativeRouteAndInTheHostForm(t *testing.T) {
	submit := workbridgev1.Action{Action: workbridgev1.ActionSubmit, Text: "done", Files: []workbridgev1.ActionFile{hostFile(outFileA)}}
	if _, err := parseAction(filesJSON(t, submit)); !errors.Is(err, errActionOutput) {
		t.Fatalf("the JSON route took files: %v", err)
	}
	got, err := parseSkillAction(filesJSON(t, submit))
	if err != nil || len(got.Files) != 1 || got.Files[0].FileID != outFileA {
		t.Fatalf("the native route: %+v %v", got, err)
	}
	for name, files := range map[string][]workbridgev1.ActionFile{
		"a path the host did not resolve": {{Path: "x.txt", FileID: outFileA, Name: "x", Bytes: 1, SHA256: strings.Repeat("ab", 32)}},
		"no file id":                      {{Name: "x", Bytes: 1, SHA256: strings.Repeat("ab", 32)}},
		"no facts":                        {{FileID: outFileA, Name: "x"}},
		"a source with facts of its own":  {{FileID: outFileA, ID: outFileB, Bytes: 5}},
		"a bad source id":                 {{FileID: outFileA, ID: "nope"}},
	} {
		a := submit
		a.Files = files
		if _, err := parseSkillAction(filesJSON(t, a)); !errors.Is(err, errActionOutput) {
			t.Errorf("%s: %v, want an invalid action", name, err)
		}
	}
	many := submit
	for i := range workbridgev1.MaxActionFiles + 1 {
		many.Files = append(many.Files, hostFile(work.OutFileID("e", "r", i)))
	}
	if _, err := parseSkillAction(filesJSON(t, many)); !errors.Is(err, errActionOutput) {
		t.Errorf("eleven files: %v", err)
	}
	other := workbridgev1.Action{Action: workbridgev1.ActionWait, Condition: "x", Files: []workbridgev1.ActionFile{hostFile(outFileA)}}
	if _, err := parseSkillAction(filesJSON(t, other)); !errors.Is(err, errActionOutput) {
		t.Errorf("files on a wait: %v", err)
	}
}

func startedWork(t *testing.T) work.State {
	t.Helper()
	s, _, _, err := work.State{}.RegisterWork(work.RegisterWorkInput{CommandRef: "reg", Origin: threadcore.OriginSystem, Work: work.Work{
		ID: testWorkID, OwnerID: "owner", RepresentativeID: "alice", ConfigRevision: "rev-1", FilesOut: true,
		Participants: []work.Participant{{ID: "alice", AgentID: "agent-a"}},
		Limits:       work.Limits{MaxParallelPerParticipant: 1, MaxAttempts: 2},
	}})
	if err != nil {
		t.Fatal(err)
	}
	s, _, _, err = s.AcceptMessage(work.AcceptMessageInput{CommandRef: "msg", Origin: threadcore.OriginHuman, ItemID: "x", MessageID: "m1", AuthorID: "owner", Text: "task", AddressedTo: "alice"})
	if err != nil {
		t.Fatal(err)
	}
	s, _, _, err = s.Schedule(work.ScheduleInput{CommandRef: "sched", Origin: threadcore.OriginSystem, ParticipantID: "alice", Attempts: []work.AttemptSlot{{AttemptID: "a1", ExecutionRequestID: "req-a1"}}})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// The files of an action follow its text in the same transition: the result and its files appear together, and a refusal of the files
// leaves the work as it was.
func TestASubmitAttachesItsFilesInOneTransition(t *testing.T) {
	s := startedWork(t)
	act, err := parseSkillAction(filesJSON(t, workbridgev1.Action{Action: workbridgev1.ActionSubmit, Text: "done", Files: []workbridgev1.ActionFile{hostFile(outFileA)}}))
	if err != nil {
		t.Fatal(err)
	}
	next, evs, _, err := applyAction(s, "ref-1", "req-a1", act, 0)
	if err != nil {
		t.Fatal(err)
	}
	if got := next.OutFilesOf(work.OutTextResult, "a1"); len(got) != 1 || got[0].ID != outFileA || got[0].State != work.OutFileAnnounced {
		t.Fatalf("files %+v", got)
	}
	kinds := make([]work.EventKind, 0, len(evs))
	for _, e := range evs {
		kinds = append(kinds, e.Kind)
	}
	if !slices.Contains(kinds, work.EventOutFilesAttached) {
		t.Fatalf("events %v", kinds)
	}
	// An id attached from a file nobody showed this turn refuses the whole action, text included.
	bad := workbridgev1.Action{Action: workbridgev1.ActionSubmit, Text: "done", Files: []workbridgev1.ActionFile{{FileID: outFileB, ID: outFileA}}}
	if _, _, _, err := applyAction(s, "ref-2", "req-a1", bad, 0); !work.IsRefusal(err) {
		t.Fatalf("an unshown source: %v", err)
	}
	if s.Attempts[0].Result != nil {
		t.Fatal("a refused action changed the work")
	}
}

// An ask attaches its files to the question.
func TestAnAskAttachesItsFilesToTheQuestion(t *testing.T) {
	s := startedWork(t)
	act, err := parseSkillAction(filesJSON(t, workbridgev1.Action{Action: workbridgev1.ActionAsk, Question: "which?", Files: []workbridgev1.ActionFile{hostFile(outFileA)}}))
	if err != nil {
		t.Fatal(err)
	}
	next, _, _, err := applyAction(s, "ref-1", "req-a1", act, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(next.Questions) != 1 || len(next.OutFilesOf(work.OutTextQuestion, next.Questions[0].ID)) != 1 {
		t.Fatalf("questions %+v files %+v", next.Questions, next.OutFiles)
	}
}
