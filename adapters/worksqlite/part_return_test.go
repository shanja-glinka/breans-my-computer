package worksqlite_test

import (
	"database/sql"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/ports"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workskillv1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/workruntime"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// returnTeam drives a team turn by turn through the native Work tool and the real store.
type returnTeam struct {
	nativeRig
	turn int
}

func newReturnTeam(t *testing.T, cooperator bool, roles ...work.RoleSpec) *returnTeam {
	t.Helper()
	return newReturnTeamFor(t, "primary task root", cooperator, roles...)
}

func newReturnTeamFor(t *testing.T, goal string, cooperator bool, roles ...work.RoleSpec) *returnTeam {
	t.Helper()
	r := &returnTeam{}
	r.dir = dataDir(t)
	r.store = openStore(t, r.dir)
	t.Cleanup(func() { closeStore(t, r.store) })
	w := work.Work{
		ID: workID, OwnerID: "owner", ConfigRevision: "v1", RepresentativeID: "lead", Coop: true, Roles: roles,
		Limits: work.Limits{MaxParallelPerParticipant: 1, MaxAttempts: 5, ContinuesPerItem: 5, MaxReviewRounds: 2},
	}
	if cooperator {
		w.Participants = []work.Participant{{ID: work.CooperatorID, AgentID: "system:cooperator", Kind: work.ParticipantCooperator}}
	}
	for _, role := range roles {
		w.Participants = append(w.Participants, work.Participant{ID: role.Key, AgentID: "agent-" + role.Key, Roles: []string{role.Key}, DefaultRole: role.Key})
	}
	r.apply(t, func(s work.State) (work.State, []work.Event, []work.Outgoing, error) {
		return s.RegisterWork(work.RegisterWorkInput{CommandRef: "register", Origin: threadcore.OriginSystem, Work: w})
	})
	if err := r.store.SetCoop(t.Context(), workID); err != nil {
		t.Fatal(err)
	}
	r.apply(t, func(s work.State) (work.State, []work.Event, []work.Outgoing, error) {
		return s.AcceptMessage(work.AcceptMessageInput{CommandRef: "accept-root", Origin: threadcore.OriginHuman, AuthorID: "owner", ItemID: "root", MessageID: "message-root", AddressedTo: "lead", Text: goal})
	})
	return r
}

// open starts the next turn of the participant.
func (r *returnTeam) open(t *testing.T, who string) workskillv1.OpenResult {
	t.Helper()
	r.turn++
	id := fmt.Sprintf("turn-%d", r.turn)
	r.start(t, who, "attempt-"+id, "exec-"+id)
	r.binding = workskillv1.Binding{Ref: workskillv1.AttemptRef{WorkID: workID, ExecutionRequestID: "exec-" + id}, HostAttemptID: "host-" + id, HostFence: "fence", HostGeneration: 1}
	r.skills = workruntime.NewSkills(r.store).WithClock(testClock())
	opened, err := r.skills.Open(t.Context(), r.binding, ports.WorkParticipantSkillsVersionV1, ports.WorkParticipantSkillsV1())
	if err != nil {
		t.Fatalf("open %s: %v", who, err)
	}
	return opened
}

// finish prepares the action, after its part was read whole, and ends the turn.
func (r *returnTeam) finish(t *testing.T, a workbridgev1.Action) work.State {
	t.Helper()
	if a.ItemID != "" {
		r.call(t, "read", workskillv1.OperationRead, workskillv1.ReadArgs{RequestID: "read", Operation: "read_result_packet", ItemID: a.ItemID})
	}
	if pending := r.prepare(t, "act", a); pending.Status != workskillv1.StatusPending {
		t.Fatalf("turn %d, %s: %+v", r.turn, a.Action, pending)
	}
	if err := r.skills.Close(t.Context(), r.binding); err != nil {
		t.Fatal(err)
	}
	if out := r.report(t, workstate.ExecutionSucceeded, "done", ""); !out.Receipt.Applied {
		t.Fatalf("turn %d, %s: %+v", r.turn, a.Action, out.Receipt)
	}
	return r.load(t)
}

func (r *returnTeam) act(t *testing.T, who string, a workbridgev1.Action) work.State {
	t.Helper()
	r.open(t, who)
	return r.finish(t, a)
}

func (r *returnTeam) reopen(t *testing.T) {
	t.Helper()
	closeStore(t, r.store)
	r.store = openStore(t, r.dir)
}

func returnNotes(s work.State) []string {
	var notes []string
	for _, m := range s.PeerMessages {
		if m.To == "owner" && strings.HasPrefix(m.Text, "## Отправлено на доработку") {
			notes = append(notes, m.Text)
		}
	}
	return notes
}

func delegateTo(who, goal, condition string) workbridgev1.Action {
	return workbridgev1.Action{
		Action: workbridgev1.ActionDelegate, Parts: []workbridgev1.DelegatedPart{{AssigneeID: who, Goal: goal}},
		Understanding: &workbridgev1.ActionUnderstanding{Summary: "A page for the elderly.", DoneWhen: []string{condition}},
	}
}

// The lead of a team without a cooperator returns a checked result once: the maker gets the reason, the person is told, the limit outlives the
// process, and only the word of the person opens another round.
func TestTheLeadOfASmallTeamReturnsAPartOnceAcrossARestart(t *testing.T) {
	r := newReturnTeam(t, false, work.RoleSpec{Key: "lead"}, work.RoleSpec{Key: "maker", ReviewBy: "checker"}, work.RoleSpec{Key: "checker"})
	s := r.act(t, "lead", delegateTo("maker", "Make the page", "The text is large."))
	part := s.Items[1].ID

	if opened := r.open(t, "maker"); opened.Lead || opened.Engineer {
		t.Fatalf("the maker is offered the return: %+v", opened)
	}
	back := workbridgev1.Action{Action: workbridgev1.ActionReturnPart, ItemID: part, Reason: "Make the text 20 px.", Criterion: 1}
	if refused := r.prepare(t, "steal", back); refused.Status != workskillv1.StatusRefused || refused.Code != "invalid_action" {
		t.Fatalf("a maker returned a part: %+v", refused)
	}
	r.finish(t, workbridgev1.Action{Action: "submit", Text: "The page is ready"})
	r.act(t, "checker", workbridgev1.Action{Action: "review_verdict", Verdict: "approved", Remarks: "Opened the page"})

	if opened := r.open(t, "lead"); !opened.Lead || opened.Engineer {
		t.Fatalf("the lead is not offered the return: %+v", opened)
	}
	r.call(t, "read-first", workskillv1.OperationRead, workskillv1.ReadArgs{RequestID: "read-first", Operation: "read_result_packet", ItemID: part})
	taste := back
	taste.Criterion, taste.OwnerQuote = 0, &workbridgev1.ActionOwnerQuote{MessageID: "message-root", Text: "I like blue"}
	if refused := r.prepare(t, "taste", taste); refused.Code != work.CodeReturnWithoutGround || refused.Field != "criterion" {
		t.Fatalf("a return without a ground: %+v", refused)
	}
	s = r.finish(t, back)
	var fix work.Item
	for _, it := range s.Items {
		if it.FixOf == part {
			fix = it
		}
	}
	if fix.AssigneeID != "maker" || fix.State != work.ItemReady || !strings.Contains(fix.Goal, back.Reason) {
		t.Fatalf("no correction for the maker: %+v", fix)
	}
	if notes := returnNotes(s); len(notes) != 1 || !strings.Contains(notes[0], back.Reason) {
		t.Fatalf("the person was told %q", notes)
	}

	r.reopen(t)
	kept, _ := r.load(t).Item(part)
	if kept.Return == nil || kept.Return.By != "lead" || kept.Return.Criterion != 1 || kept.Return.Reason != back.Reason || kept.Return.Seq == 0 {
		t.Fatalf("the return is lost: %+v", kept.Return)
	}
	r.act(t, "maker", workbridgev1.Action{Action: "submit", Text: "The text is larger"})
	r.act(t, "checker", workbridgev1.Action{Action: "review_verdict", Verdict: "approved", Remarks: "Opened the page again"})
	r.open(t, "lead")
	r.call(t, "read-again", workskillv1.OperationRead, workskillv1.ReadArgs{RequestID: "read-again", Operation: "read_result_packet", ItemID: part})
	if refused := r.prepare(t, "second", back); refused.Code != work.CodeReturnSpent || !strings.Contains(strings.Join(refused.Recovery, " "), "ask the owner") {
		t.Fatalf("a second return by itself: %+v", refused)
	}
	s = r.finish(t, workbridgev1.Action{Action: "ask", Question: "It still does not fit. What next?", Options: []workbridgev1.ActionOption{{Label: "Fix it again", Value: "Fix it again"}, {Label: "Stop", Value: "Stop"}}})
	question := s.Questions[len(s.Questions)-1]
	r.apply(t, func(s work.State) (work.State, []work.Event, []work.Outgoing, error) {
		return s.AcceptMessage(work.AcceptMessageInput{CommandRef: "answer", Origin: threadcore.OriginHuman, AuthorID: "owner", MessageID: "answer", Text: "Fix it again", ReplyToQuestionID: question.ID})
	})
	if s = r.act(t, "lead", back); len(returnNotes(s)) != 2 {
		t.Fatalf("the answer of the person opened no round: %q", returnNotes(s))
	}
}

// A question of the maker for the person comes to the lead first. The lead is refused, in words, a report that leaves it open, passes it on, and the
// answer of the person goes back to the maker.
func TestTheQuestionOfAMakerGoesThroughTheLead(t *testing.T) {
	r := newReturnTeam(t, false, work.RoleSpec{Key: "lead"}, work.RoleSpec{Key: "maker"})
	s := r.act(t, "lead", delegateTo("maker", "Make the page", "The text is large."))
	part := s.Items[1].ID
	s = r.act(t, "maker", workbridgev1.Action{Action: "ask", Question: "Where are the bookings kept?"})
	if len(s.Questions) != 1 || s.Questions[0].AddressedTo != "lead" || s.Questions[0].ToPerson {
		t.Fatalf("the person is asked past the lead: %+v", s.Questions)
	}
	r.reopen(t)
	r.open(t, "lead")
	refused := r.prepare(t, "leave", workbridgev1.Action{Action: "submit", Text: "Going on", Audience: workbridgev1.AudienceTeam})
	if refused.Code != work.CodeQuestionOpen || !strings.Contains(refused.Message, s.Questions[0].ID) || !strings.Contains(strings.Join(refused.Recovery, " "), "relay_question") {
		t.Fatalf("a report over an open question: %+v", refused)
	}
	s = r.finish(t, workbridgev1.Action{Action: "relay_question", QuestionID: s.Questions[0].ID})
	relayed := s.Questions[len(s.Questions)-1]
	if !relayed.ToPerson || relayed.AskedBy != "maker" {
		t.Fatalf("the question was not passed on: %+v", relayed)
	}
	s = r.apply(t, func(s work.State) (work.State, []work.Event, []work.Outgoing, error) {
		return s.AcceptMessage(work.AcceptMessageInput{CommandRef: "answer", Origin: threadcore.OriginHuman, AuthorID: "owner", MessageID: "answer", Text: "In a notebook", ReplyToQuestionID: relayed.ID})
	})
	if it, _ := s.Item(part); it.State != work.ItemReady || it.AssigneeID != "maker" {
		t.Fatalf("the answer did not reach the maker: %+v", it)
	}
}

// In Development the returned board comes back to the cooperator, and its next turn is told to post one correction and one check.
func TestTheLeadReturnsTheBoardOfDevelopment(t *testing.T) {
	r := newReturnTeam(t, true, work.RoleSpec{Key: "lead"}, work.RoleSpec{Key: "analyst", DevelopmentStep: work.DevelopmentPlan},
		work.RoleSpec{Key: "executor", DevelopmentStep: work.DevelopmentBuild, ReviewBy: "reviewer"}, work.RoleSpec{Key: "reviewer"}, work.RoleSpec{Key: "acceptor", DevelopmentStep: work.DevelopmentVerify})
	child := func(s work.State, board, role string) string {
		i := slices.IndexFunc(s.Items, func(it work.Item) bool { return it.ParentID == board && it.Role == role })
		if i < 0 {
			t.Fatalf("no task of %s", role)
		}
		return s.Items[i].ID
	}
	s := r.act(t, "lead", delegateTo(work.CooperatorID, "Build the page", "The text is large."))
	board := s.Items[1].ID
	s = r.act(t, work.CooperatorID, workbridgev1.Action{Action: "delegate", Parts: []workbridgev1.DelegatedPart{{Role: "analyst", Goal: "Plan"}}})
	plan := child(s, board, "analyst")
	r.act(t, "analyst", workbridgev1.Action{Action: "submit", Text: "Plan ready", Evidence: []string{"plan", `{"goal":"Add x","check":"go test ./x","files":["src/x"]}`}})
	r.act(t, work.CooperatorID, workbridgev1.Action{Action: "accept_part", ItemID: plan})
	s = r.act(t, work.CooperatorID, workbridgev1.Action{Action: "delegate", Parts: []workbridgev1.DelegatedPart{
		{Role: "executor", Goal: "Add x to src/x and run go test ./x", AfterItems: []string{plan}},
		{Role: "acceptor", Goal: "Check the entire original scenario", After: []int{0}, AfterItems: []string{plan}},
	}})
	r.act(t, "executor", workbridgev1.Action{Action: "submit", Text: "Built", Evidence: []string{"go test ./x passed"}})
	r.act(t, "reviewer", workbridgev1.Action{Action: "review_verdict", Verdict: "approved", Remarks: "The diff and the tests are checked"})
	r.act(t, work.CooperatorID, workbridgev1.Action{Action: "accept_part", ItemID: child(s, board, "executor")})
	r.act(t, "acceptor", workbridgev1.Action{Action: "submit", Text: "Passed", Evidence: []string{"verified", "opened the page"}})
	r.act(t, work.CooperatorID, workbridgev1.Action{Action: "accept_part", ItemID: child(s, board, "acceptor")})
	r.act(t, work.CooperatorID, workbridgev1.Action{Action: "submit", Text: "The page is ready"})

	s = r.act(t, "lead", workbridgev1.Action{Action: workbridgev1.ActionReturnPart, ItemID: board, Reason: "Make the text 20 px.", OwnerQuote: &workbridgev1.ActionOwnerQuote{MessageID: "message-root", Text: "primary task"}})
	if it, _ := s.Item(board); it.State != work.ItemReady || it.AssigneeID != work.CooperatorID || it.Return == nil || it.Return.OwnerQuote == nil || it.Return.OwnerQuote.Text != "primary task" {
		t.Fatalf("the board did not come back: %+v", it)
	}
	if len(returnNotes(s)) != 1 {
		t.Fatalf("the person was told %q", returnNotes(s))
	}
	r.reopen(t)
	r.open(t, work.CooperatorID)
	snapshot, _ := r.load(t).AttemptSnapshot(r.binding.Ref.ExecutionRequestID)
	if !strings.Contains(snapshot.Context, "Make the text 20 px.") {
		t.Fatal("the cooperator is not told why the board came back")
	}
	before := len(r.load(t).Items)
	verified := child(r.load(t), board, "acceptor")
	s = r.finish(t, workbridgev1.Action{Action: "delegate", Parts: []workbridgev1.DelegatedPart{
		{Role: "executor", Goal: "Make the text 20 px.", AfterItems: []string{plan, verified}},
		{Role: "acceptor", Goal: "Check the entire original scenario", After: []int{0}, AfterItems: []string{plan, verified}},
	}})
	if len(s.Items) != before+2 {
		t.Fatalf("the correction and its check were not posted: %d tasks, want %d", len(s.Items), before+2)
	}
}

// A database of the program before the returns opens, its parts were returned by nobody, and a return then keeps.
func TestADatabaseBeforeTheReturnsOpens(t *testing.T) {
	dir := dataDir(t)
	store := openStore(t, dir)
	registerSample(t, store)
	closeStore(t, store)
	db, err := sql.Open("sqlite3", filepath.Join(dir, "work.db"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(t.Context(), dropProjectConditionsSQL+` ALTER TABLE items DROP COLUMN part_return; PRAGMA user_version = 81`); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	store = openStore(t, dir)
	defer closeStore(t, store)
	st, err := store.Load(t.Context(), workID)
	if err != nil {
		t.Fatal(err)
	}
	for _, it := range st.Items {
		if it.Return != nil {
			t.Fatalf("a return out of nowhere: %+v", it.Return)
		}
	}
	// The largest return the domain takes, in signs that JSON writes longest, still fits its column.
	largest := &work.PartReturn{By: "lead", Reason: strings.Repeat("<", 800), OwnerQuote: &work.OwnerQuote{MessageID: "m", Text: strings.Repeat("<", 1200)}, Seq: 1, Attempt: "a"}
	if _, _, err := store.Apply(t.Context(), workID, "return", "fp", func(s work.State) (work.State, []work.Event, []work.Outgoing, error) {
		next := s
		next.Items = slices.Clone(s.Items)
		next.Items[0].Return = largest
		return next, nil, nil, nil
	}); err != nil {
		t.Fatal(err)
	}
	if st, err = store.Load(t.Context(), workID); err != nil || st.Items[0].Return == nil || st.Items[0].Return.OwnerQuote.Text != largest.OwnerQuote.Text {
		t.Fatalf("%+v, %v", st.Items[0].Return, err)
	}
}
