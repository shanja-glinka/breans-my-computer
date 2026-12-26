package workruntime

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/servicev1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workskillv1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

type serviceReadStore struct {
	*workImageStore
	records int
	calls   []workbridgev1.ServiceReadBody
	after   func()
}

func (s *serviceReadStore) RecordToolCall(_ context.Context, workID, execution, role, name, digest, outcome string, _ int64) error {
	if workID == "work" && execution == "execution" && role == "researcher" && name == "service" && digest == name && outcome == toolOutcomeOK {
		s.records++
	}
	return nil
}

func (s *serviceReadStore) ReadService(_ context.Context, body workbridgev1.ServiceReadBody) (servicev1.Response, error) {
	s.calls = append(s.calls, body)
	if s.after != nil {
		s.after()
	}
	return servicev1.Response{Text: "private answer", Foreign: true}, nil
}

func TestServiceReadChecksAssignmentAndAttemptBeforeReturningData(t *testing.T) {
	for _, tc := range []struct {
		name, op, code string
		sent           bool
	}{
		{"read", "read", "", true},
		{"write", "change", servicev1.ChangeInChat, false},
		{"unknown operation", "publish", servicev1.ChangeInChat, false},
		{"forged authority", "read", workskillv1.CodeToolArguments, false},
		{"duplicate fields", "read", workskillv1.CodeToolArguments, false},
		{"another author", "read", workskillv1.CodeToolRefused, false},
		{"lead", "read", workskillv1.CodeToolRefused, false},
		{"cooperator", "read", workskillv1.CodeToolRefused, false},
		{"cancelled", "read", workskillv1.CodeToolRefused, true},
		{"closed session", "read", workskillv1.CodeToolRefused, true},
		{"changed source", "read", workskillv1.CodeToolRefused, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			binding := workskillv1.Binding{
				Ref:           workskillv1.AttemptRef{WorkID: "work", ExecutionRequestID: "execution"},
				HostAttemptID: "host-attempt", HostFence: "fence", HostGeneration: 1,
			}
			state := telegramWriteState()
			state.Work.ConfigRevision, state.Work.RepresentativeID = "v1", "lead"
			state.Items[0].State, state.Items[0].Generation, state.Items[0].AssigneeID = work.ItemRunning, 1, "agent"
			state.Messages[0].Text = "Read the tea inventory."
			state.Attempts = []work.Attempt{{
				ItemID: state.Items[0].ID, ExecutionRequestID: binding.Ref.ExecutionRequestID,
				ParticipantID: "agent", Generation: 1, Snapshot: work.Snapshot{Schema: true, ConfigRevision: "v1", Role: "researcher"},
			}}
			s := &serviceReadStore{workImageStore: &workImageStore{
				state: state, session: workstate.SkillSession{Data: mustJSON(skillMetadata{Native: true, Binding: binding})},
			}}
			args := map[string]string{"op": tc.op, "service": "Inventory", "tool": "find", "arguments": `{"item":"tea"}`}
			switch tc.name {
			case "forged authority":
				args["ownerId"] = "stranger"
			case "duplicate fields":
				args["arguments"] = `{"item":"tea","item":"coffee"}`
			case "another author":
				s.state.Messages[0].AuthorID = "stranger"
			case "lead":
				s.state.Work.RepresentativeID = "agent"
			case "cooperator":
				s.state.Work.LocalCooperatorID = "agent"
			case "cancelled":
				s.after = func() { s.state.Attempts[0].Outcome = work.OutcomeCancelled }
			case "closed session":
				s.after = func() { s.session.Data = mustJSON(skillMetadata{Native: true, Binding: binding, Closed: true}) }
			case "changed source":
				s.after = func() { s.state.Messages[0].Text = "Do something else." }
			}
			uc := NewRoleToolCalls(s, s, nil, imageToolUnusedExecutor{}, fixedClock{}, "").WithServices(s)
			call := workskillv1.ToolCall{Name: "service", Arguments: args}
			out, err := uc.Call(t.Context(), binding, call)
			if err != nil || out.Code != tc.code || (len(s.calls) == 1) != tc.sent {
				t.Fatalf("read: %+v, %v, calls %v", out, err, s.calls)
			}
			if tc.code != "" {
				if out.Status != workskillv1.StatusRefused || len(out.Data) != 0 || s.records != 0 || strings.Contains(out.Message, "private answer") {
					t.Fatalf("private answer escaped a refusal: %+v", out)
				}
				return
			}
			var data workskillv1.ToolOutcome
			if out.Status != workskillv1.StatusApplied || json.Unmarshal(out.Data, &data) != nil || data.Output != "private answer" || s.records != 1 ||
				!strings.HasPrefix(s.calls[0].Key, "execution:") || s.calls[0].ConfigRevision != "v1" || string(s.calls[0].Args.Arguments) != args["arguments"] {
				t.Fatalf("missing answer or evidence: %+v, calls %+v", out, s.calls)
			}
			if _, err := uc.Call(t.Context(), binding, call); err != nil || len(s.calls) != 2 || s.calls[0].Key == s.calls[1].Key {
				t.Fatalf("separate tool calls shared a key: %+v, %v", s.calls, err)
			}
		})
	}
}

func TestServiceDiscoveryOmitsWritesAndBoundsAnswers(t *testing.T) {
	answer := servicev1.Response{Services: []servicev1.Listed{{Tool: "read_stock"}, {Tool: "change_stock", Changes: true}}}
	list := serviceAnswer(answer, servicev1.OpList)
	if !strings.Contains(string(list.Data), "read_stock") || strings.Contains(string(list.Data), "change_stock") {
		t.Fatalf("read-only discovery: %s", list.Data)
	}
	answer.Tool = &servicev1.Described{Listed: answer.Services[1]}
	if got := serviceAnswer(answer, servicev1.OpTool); got.Code != servicev1.ChangeInChat || len(got.Data) > 0 {
		t.Fatalf("write schema escaped: %+v", got)
	}
	if got := serviceAnswer(servicev1.Response{Code: servicev1.PressRequired, Text: "private"}, servicev1.OpRead); got.Code != servicev1.PressRequired || !strings.Contains(got.Message, "approval") || len(got.Data) != 0 {
		t.Fatalf("wrong reason for a protected read: %+v", got)
	}
	long := servicev1.Listed{Tool: "inventory", About: strings.Repeat("a", servicev1.MaxText/2)}
	page := serviceAnswer(servicev1.Response{Services: []servicev1.Listed{long, long}}, servicev1.OpList)
	var bounded workskillv1.ToolOutcome
	var description servicev1.Response
	if json.Unmarshal(page.Data, &bounded) != nil || !bounded.Truncated || json.Unmarshal([]byte(bounded.Output), &description) != nil || len(description.Services) != 1 {
		t.Fatal("a truncated service list must keep complete, readable entries")
	}
	got := serviceAnswer(servicev1.Response{Text: "x" + strings.Repeat("🍵", 6000)}, servicev1.OpRead)
	var data workskillv1.ToolOutcome
	if err := json.Unmarshal(got.Data, &data); err != nil || !data.Truncated || !utf8.ValidString(data.Output) || len(data.Output) != servicev1.MaxText-3 {
		t.Fatalf("bounded result: %v, %d bytes", err, len(data.Output))
	}
}
