package hostworker

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/loopv1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/orchv1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/skillcatalogv1"
	ws1 "github.com/shanja-glinka/agent-threads/services/main/internal/wire/worksessionv1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/variables"
)

type registryProbe struct {
	fakeLoopLink
	reads, opens, runs int
	receipt            loopv1.ActReceipt
}

func (p *registryProbe) List() ([]ws1.Variable, error) {
	p.reads++
	return []ws1.Variable{{Name: "ONE", Purpose: "Read", Kind: "token", Revision: 9, UpdatedAt: "private"}}, nil
}

func (p *registryProbe) Resolve(names []string) (values map[string]string, addresses []string, err error) {
	p.opens++
	return map[string]string{names[0]: "ephemeral"}, []string{"*"}, nil
}

func (p *registryProbe) Act(ctx context.Context, in loopv1.ActRequest) (loopv1.ActReceipt, error) {
	_, _ = p.fakeLoopLink.Act(ctx, in)
	return p.receipt, nil
}

func registryTurn(t *testing.T) (*AssistantLoops, *loopSession, *setAccess, *registryProbe, ports.ToolCall) {
	t.Helper()
	l, s, _, devices := handsFixture(t)
	p := &registryProbe{receipt: loopv1.ActReceipt{Status: loopv1.ActApplied, Code: loopv1.VariablePermit}}
	devices.until = time.Now().Add(time.Hour)
	l.cfg.Link = p
	l.UseVariables(p, func(_ context.Context, argv []string, _ string, values map[string]string, addresses []string) (string, error) {
		if values["ONE"] != "ephemeral" || len(argv) != 2 || argv[1] != "two words" || len(addresses) != 1 || addresses[0] != "*" {
			t.Fatal("wrong selection or command")
		}
		p.runs++
		return "filtered", nil
	})
	first := s.st.Inputs["owner"]
	first.Args.Input.Kind = loopv1.KindMessage
	first.Args.Manifest.ToolProfile = loopv1.ToolProfileComputer
	first.Args.Manifest.Tools = []loopv1.ManifestTool{{Name: loopv1.ToolVariables}}
	return l, s, devices, p, ports.ToolCall{Tool: loopv1.ToolVariables, ThreadID: "thread", TurnID: "turn", CallID: "id", Arguments: json.RawMessage(`{"op":"run","argv":["client","two words"],"names":["ONE"]}`)}
}

func TestVariablePublicListAndOwnerBoundary(t *testing.T) {
	for _, test := range []string{"owner", "group", "shared", "forwarded", "correspondence", "ended", "absent"} {
		t.Run(test, func(t *testing.T) {
			l, s, devices, p, call := registryTurn(t)
			devices.open = nil
			first := s.st.Inputs["owner"]
			switch test {
			case "owner":
				first.Args.Manifest.Hands, s.st.Hands = false, false
			case "group":
				first.Args.Manifest.ToolProfile = loopv1.ToolProfileGroupText
			case "shared":
				l.cfg.System = true
			case "forwarded":
				first.Args.Input.HandsOff = loopv1.HandsNotAsked
			case "correspondence":
				first.Args.Input.TelegramScope = "peer"
			case "ended":
				s.st.ActiveTurn = ""
			case "absent":
				first.Args.Manifest.Tools = nil
			}
			call.Arguments = json.RawMessage(`{"op":"list"}`)
			out := l.toolCall(t.Context(), call)
			if test == "owner" {
				if !out.Success || out.Text != `[{"name":"ONE","purpose":"Read","kind":"token","addresses":[]}]` {
					t.Fatalf("public projection: %+v", out)
				}
			} else if out.Success || p.reads != 0 || len(p.all()) != 0 {
				t.Fatal("registry was exposed")
			}
			if p.opens != 0 {
				t.Fatal("list opened a value")
			}
		})
	}
}

func TestVariableAccessAndReplay(t *testing.T) {
	for _, test := range []string{"owner", "closed", "assignment", "assignment-closed", "earlier", "now", "replayed", "noWord", "noHands"} {
		t.Run(test, func(t *testing.T) {
			l, s, devices, p, call := registryTurn(t)
			if strings.HasPrefix(test, "assignment") {
				s.st.Inputs["owner"].Args.Input.Kind = loopv1.KindAssignment
			}
			switch test {
			case "closed", "assignment-closed":
				devices.open = nil
			case "earlier":
				s.st.OwnWordsThread = ""
			case "now":
				call.SearchedNow = true
			case "replayed":
				p.receipt.Replayed = true
			case "noWord":
				s.st.HandsWord = ""
			case "noHands":
				s.st.Inputs["owner"].Args.Manifest.Hands = false
			}
			out := l.toolCall(t.Context(), call)
			if test == "owner" || test == "assignment" {
				if !out.Success || out.Text != "filtered" || p.runs != 1 || !s.st.TurnHands {
					t.Fatalf("not run: %+v", out)
				}
			} else if out.Success || p.opens != 0 {
				t.Fatal("command opened a value")
			}
		})
	}
}

func TestVariablePressBindsOneExactCommand(t *testing.T) {
	l, s, _, p, call := registryTurn(t)
	s.markForeignTurn("turn")
	s.pauseHandsForRead()
	p.receipt.Code, p.receipt.MessageID, p.receipt.Replayed = loopv1.VariablePrompt, "question", true
	if out := l.toolCall(t.Context(), call); !out.Success || p.opens != 0 || s.st.VariableQuestion != "question" {
		t.Fatalf("confirmation: %+v", out)
	}
	input := &s.st.Inputs["owner"].Args.Input
	input.Kind, input.Choice = loopv1.KindChoice, &loopv1.ChoiceInput{QuestionID: "question"}
	s.st.HandsWord = "button"
	p.receipt.Code = loopv1.VariableConfirmed
	if out := l.toolCall(t.Context(), call); out.Success || p.opens != 0 {
		t.Fatal("replayed approval ran")
	}
	p.receipt.Replayed = false
	changed := call
	changed.Arguments = json.RawMessage(`{"op":"run","argv":["client","different"],"names":["ONE"]}`)
	if out := l.toolCall(t.Context(), changed); out.Success || p.opens != 0 {
		t.Fatal("approval followed a changed command")
	}
	if out := l.toolCall(t.Context(), call); !out.Success || p.runs != 1 {
		t.Fatalf("confirmed run failed: %+v", out)
	}
	if out := l.toolCall(t.Context(), call); out.Success || p.runs != 1 {
		t.Fatal("approval reused")
	}
}

// The person learns why a command failed only through the agent.
func TestVariableFailureReachesTheAgent(t *testing.T) {
	l, s, _, _, call := registryTurn(t)
	l.runVariable = func(context.Context, []string, string, map[string]string, []string) (string, error) {
		return "", variables.Exited(22, "HTTP 401 [redacted]")
	}
	got := l.toolCall(t.Context(), call)
	if got.Success || !got.Foreign || !strings.Contains(got.Text, "exit code 22") || !strings.Contains(got.Text, "HTTP 401 [redacted]") || !strings.Contains(got.Text, "Tell the owner") {
		t.Fatalf("the agent lost the reason: %+v", got)
	}
	req, err := s.toolRequest(call, []string{"owner"})
	if err != nil {
		t.Fatal(err)
	}
	req.Tool = loopv1.ToolComputerTask
	l.rememberVariableParent(s, req)
	parent := &orchv1.LoopParent{TaskID: "owner", ActionKey: req.ActionKey, CallID: call.CallID, Workspace: true}
	ctx := context.WithValue(t.Context(), variableApprovedKey{}, true)
	role := l.RunVariableRole(ctx, parent, t.TempDir(), []string{"client", "two words"}, []string{"ONE"})
	if role.Code != "" || role.ExitCode != 22 || !strings.Contains(role.Output, "HTTP 401") {
		t.Fatalf("a failed role command looks refused: %+v", role)
	}
}

func TestVariableRoleUsesTheParentGate(t *testing.T) {
	for _, test := range []string{"same", "other", "closed", "foreign", "noWorkspace"} {
		t.Run(test, func(t *testing.T) {
			l, s, devices, p, call := registryTurn(t)
			req, err := s.toolRequest(call, []string{"owner"})
			if err != nil {
				t.Fatal(err)
			}
			req.Tool = loopv1.ToolComputerTask
			parent := &orchv1.LoopParent{TaskID: "owner", ActionKey: req.ActionKey, CallID: call.CallID, Workspace: true}
			l.rememberVariableParent(s, req)
			switch test {
			case "other":
				parent.TaskID = "other"
			case "closed":
				devices.open = nil
			case "foreign":
				s.markForeignTurn("turn")
			case "noWorkspace":
				parent.Workspace = false
			}
			out := l.RunVariableRole(t.Context(), parent, t.TempDir(), []string{"client", "two words"}, []string{"ONE"})
			if test == "same" {
				if out.Output != "filtered" || p.runs != 1 {
					t.Fatalf("helper did not run: %+v", out)
				}
			} else if out.Code != "tool_refused" || p.opens != 0 {
				t.Fatal("helper escaped its parent")
			}
		})
	}
}

type roleApproval struct {
	ports.PersonalRoleToolLink
	VariableRoleRunner
	response string
	request  orchv1.PersonalRoleToolHostRequest
}

func (a *roleApproval) VariableRoleAccess(*orchv1.LoopParent) (eligible, press bool) {
	return true, false
}

func (a *roleApproval) ConfirmVariableRole(_ context.Context, in orchv1.PersonalRoleToolHostRequest) (orchv1.PersonalRoleToolHostResponse, error) {
	a.request = in
	return orchv1.PersonalRoleToolHostResponse{Allowed: true, Reason: a.response}, nil
}

func TestVariableRoleConfirmation(t *testing.T) {
	for _, code := range []string{"", orchv1.VariableRolePermit, orchv1.VariableRoleConfirmed} {
		link := &roleApproval{response: code}
		ctx := context.WithValue(t.Context(), variableReadKey{}, true)
		got := authorizeVariableRole(ctx, link, link, ports.Envelope{AttemptID: "a", Fence: 1}, ports.PersonalRoleToolCall{ToolName: "client", Arguments: map[string]string{"report": "week"}}, "journal")
		if !link.request.VariablePress || link.request.VariableCallID != "journal" || link.request.Arguments["report"] != "week" || (got != nil) != (code == orchv1.VariableRoleConfirmed) {
			t.Fatalf("invalid decision for %q", code)
		}
	}
}

type replacingAccess struct {
	*setAccess
	cancel context.CancelFunc
}

func (a *replacingAccess) WatchAccess(_ string, _ time.Time, cancel context.CancelFunc) func() {
	a.cancel = cancel
	return func() { a.cancel = nil }
}

func TestVariableReplacementCancelsRunner(t *testing.T) {
	l, _, devices, _, call := registryTurn(t)
	access := &replacingAccess{setAccess: devices}
	l.cfg.Devices = access
	ran := false
	l.runVariable = func(ctx context.Context, _ []string, _ string, _ map[string]string, _ []string) (string, error) {
		ran = true
		if access.cancel == nil {
			t.Fatal("runner started before registration")
		}
		access.until = time.Now().Add(time.Minute)
		access.cancel()
		if ctx.Err() != context.Canceled {
			t.Fatal("replacement did not cancel the runner")
		}
		return "late output", nil
	}
	if got := l.toolCall(t.Context(), call); got.Success || got.Text != variableBlocked || !ran || access.cancel != nil {
		t.Fatalf("unexpected replacement outcome: %+v", got)
	}
}

func TestVariableDeadlineCancelsWithoutClosure(t *testing.T) {
	for _, mode := range []string{"direct", "helper", "ordinary"} {
		t.Run(mode, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				l, s, devices, _, call := registryTurn(t)
				until := time.Now().Add(5 * time.Second)
				devices.until = until
				ran := false
				l.runVariable = func(ctx context.Context, _ []string, _ string, _ map[string]string, _ []string) (string, error) {
					ran = true
					if deadline, ok := ctx.Deadline(); !ok || !deadline.Equal(until) {
						t.Fatalf("runner deadline %v, want %v", deadline, until)
					}
					// Renewal must not keep the original command alive.
					devices.until = until.Add(time.Hour)
					<-ctx.Done()
					if ctx.Err() != context.DeadlineExceeded || !time.Now().Equal(until) {
						t.Fatal("runner did not stop at the signed deadline")
					}
					return "late output", nil
				}
				if mode == "direct" {
					if got := l.toolCall(t.Context(), call); got.Success || got.Text != variableBlocked {
						t.Fatalf("expired command returned %+v", got)
					}
				} else {
					if mode == "ordinary" {
						s.st.Hands, s.st.HandsWord = false, ""
						m := &s.st.Inputs["owner"].Args.Manifest
						m.Hands = false
						m.Role = &loopv1.ManifestRole{BindingGeneration: 1, RevisionID: "rev", Digest: "digest", Grant: &orchv1.PersonalRoleGrant{Tools: []orchv1.PersonalRoleTool{{Name: "client", Variables: []string{"ONE"}}}}}
					}
					req, err := s.toolRequest(call, []string{"owner"})
					if err != nil {
						t.Fatal(err)
					}
					req.Tool = loopv1.ToolComputerTask
					l.rememberVariableParent(s, req)
					parent := &orchv1.LoopParent{TaskID: "owner", ActionKey: req.ActionKey, CallID: call.CallID, Workspace: true}
					if got := l.RunVariableRole(t.Context(), parent, t.TempDir(), []string{"client", "two words"}, []string{"ONE"}); got.Code != "tool_refused" || got.Output != "" {
						t.Fatalf("expired helper returned %+v", got)
					}
				}
				if !ran || s.variableCall != nil {
					t.Fatal("expected a running command followed by cleanup")
				}
			})
		})
	}
}

func TestVariableTurnEndsBeforeDelivery(t *testing.T) {
	l, s, _, _, call := registryTurn(t)
	l.runVariable = func(ctx context.Context, _ []string, _ string, _ map[string]string, _ []string) (string, error) {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.stopTurnVariable("previous")
		if ctx.Err() != nil {
			t.Fatal("an unrelated turn stopped the command")
		}
		s.stopTurnVariable(call.TurnID)
		if ctx.Err() == nil {
			t.Fatal("a direct command outlived its turn")
		}
		return "late output", nil
	}
	if got := l.toolCall(t.Context(), call); got.Success || got.Text != variableBlocked {
		t.Fatal("an ended turn returned output")
	}
}

func TestVariableCloseCancelsBeforeDelivery(t *testing.T) {
	l, s, _, _, call := registryTurn(t)
	started := make(chan struct{})
	result := make(chan ports.ToolResult, 1)
	l.runVariable = func(ctx context.Context, _ []string, _ string, _ map[string]string, _ []string) (string, error) {
		close(started)
		<-ctx.Done()
		return "late output", nil
	}
	go func() { result <- l.toolCall(t.Context(), call) }()
	select {
	case <-started:
	case out := <-result:
		t.Fatalf("runner skipped: %+v", out)
	}
	s.mu.Lock()
	markHandsStop(s, handsOwnerStop)
	s.mu.Unlock()
	out := <-result
	if out.Success || strings.Contains(out.Text, "late output") {
		t.Fatal("closed access returned output")
	}
}

func TestVariableRecoveryRequiresDifferentBoot(t *testing.T) {
	if !differentBoot("first", "second") || differentBoot("first", "first") || differentBoot(unknownBoot, "second") || differentBoot("first", "") {
		t.Fatal("only two distinct known system boots prove shutdown")
	}
}

func TestVariableUnconfirmedShutdownKeepsAccessClosed(t *testing.T) {
	l, s, devices, _, call := registryTurn(t)
	s.st.Key = s.key
	l.runVariable = func(ctx context.Context, _ []string, _ string, _ map[string]string, _ []string) (string, error) {
		s.mu.Lock()
		markHandsStop(s, handsOwnerStop)
		s.mu.Unlock()
		<-ctx.Done()
		return "", &variables.Failure{Reason: "No shutdown proof.", StopUnconfirmed: true}
	}
	if got := l.toolCall(t.Context(), call); got.Success || got.Text != variableBlocked {
		t.Fatal("returned a revoked command result")
	}
	// The provider has already gone. Its disappearance does not prove that
	// the local command stopped.
	s.server = nil
	devices.open, devices.closed = nil, []string{s.st.ConversationID}
	m, _ := consentSessions(t, devices)
	m.UseAssistantHands(l)
	for range 2 {
		m.applyDevices(t.Context())
		if len(devices.closed) != 1 || !s.handsStopping || s.st.VariableBoot == "" {
			t.Fatal("access closure acknowledged without proof of shutdown")
		}
	}
	restarted := NewAssistantLoops(l.cfg)
	restarted.ctx = t.Context()
	if err := restarted.loadState(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := restarted.stopConversationHands(t.Context(), s.st.ConversationID, handsOwnerStop); err == nil {
		t.Fatal("a host restart was mistaken for proof of shutdown")
	}
}

func TestVariableSteeredHelperSurvivesChoiceThread(t *testing.T) {
	l, s, devices, p, call := registryTurn(t)
	steer := *s.st.Inputs["owner"]
	steer.Args.Input.CommandID = "last"
	s.st.Inputs["last"] = &steer
	s.seen = map[string]bool{"last": true}
	s.st.TurnInputs = append(s.st.TurnInputs, "last")
	m := &s.st.Inputs["owner"].Args.Manifest
	m.Tools = append(m.Tools, loopv1.ManifestTool{Name: loopv1.ToolComputerTask})
	m.HelperTextLimitRunes = 1024
	call.Tool = loopv1.ToolComputerTask
	call.Arguments, _ = json.Marshal(loopv1.ComputerTaskArgs{Op: loopv1.ComputerOpContinue, HelperTaskID: "job", Goal: "Continue the report"})
	p.receipt = loopv1.ActReceipt{Status: loopv1.ActRefused, Code: "unavailable", Text: "Unavailable."}
	_ = l.toolCall(t.Context(), call)
	parent := &orchv1.LoopParent{TaskID: "last", ActionKey: loopv1.ActionKey(call.ThreadID, call.TurnID, call.CallID), CallID: call.CallID, Workspace: true}
	if ok, _ := l.VariableRoleAccess(parent); !ok {
		t.Fatal("wrong parent")
	}
	delete(l.threads, s.st.ThreadID)
	s.st.ThreadID = "choice"
	s.st.OwnWordsThread = "choice"
	if ok, press := l.VariableRoleAccess(parent); !ok || !press {
		t.Fatal("lost proof or waived confirmation")
	}
	ctx := context.WithValue(t.Context(), variableApprovedKey{}, true)
	out := l.RunVariableRole(ctx, parent, t.TempDir(), []string{"client", "two words"}, []string{"ONE"})
	if out.Output != "filtered" || p.runs != 1 {
		t.Fatal("confirmed helper failed")
	}
	devices.open = nil
	if ok, _ := l.VariableRoleAccess(parent); ok {
		t.Fatal("closed gate")
	}
}

func TestVariableForeignSkillMustUseRole(t *testing.T) {
	l, s, _, p, call := registryTurn(t)
	skill := skillcatalogv1.ReadResponse{Commands: []skillcatalogv1.Command{{Name: "client", Command: "client"}}}
	if !skillNeedsRole(skill) || !l.recordSkillRead(call.ThreadID, loopv1.SkillReadProof{Ref: "skill"}, skillNeedsRole(skill)) {
		t.Fatal("foreign skill untracked")
	}
	if out := l.toolCall(t.Context(), call); out.Success || p.opens != 0 || len(p.all()) != 0 {
		t.Fatal("foreign command bypassed role check")
	}
	if !loopThreadFresh(s.st, s.st.Inputs["owner"].Args) {
		t.Fatal("next owner turn would retain restricted context")
	}
	skill.TrustedToolNames = []string{"client"}
	if skillNeedsRole(skill) {
		t.Fatal("trusted commands blocked")
	}
}

func TestVariableOrdinaryRoleNeedsSignedChatAccess(t *testing.T) {
	for _, test := range []string{"open", "closed", "unrelated", "revoked", "foreign", "assignment", "assignmentClosed", "noRole"} {
		t.Run(test, func(t *testing.T) {
			l, s, devices, p, call := registryTurn(t)
			s.st.Hands, s.st.HandsWord = false, ""
			first := &s.st.Inputs["owner"].Args
			first.Manifest.Hands = false
			first.Manifest.Role = &loopv1.ManifestRole{BindingGeneration: 1, RevisionID: "rev", Digest: "digest", Grant: &orchv1.PersonalRoleGrant{Tools: []orchv1.PersonalRoleTool{{Name: "client", Variables: []string{"ONE"}}}}}
			if strings.HasPrefix(test, "assignment") {
				first.Input.Kind = loopv1.KindAssignment
			}
			if test == "closed" || test == "assignmentClosed" {
				devices.open = nil
			}
			if test == "unrelated" {
				devices.open = []string{"other"}
			}
			if test == "foreign" {
				s.st.VariableSkillThread = s.st.ThreadID
			}
			if test == "noRole" {
				first.Manifest.Role = nil
			}
			if got := l.toolCall(t.Context(), call); got.Success || p.opens != 0 {
				t.Fatal("generic run escaped into ordinary chat")
			}
			req, err := s.toolRequest(call, []string{"owner"})
			if err != nil {
				t.Fatal(err)
			}
			req.Tool = loopv1.ToolComputerTask
			parent := &orchv1.LoopParent{TaskID: "owner", ActionKey: req.ActionKey, CallID: call.CallID, Workspace: true}
			l.rememberVariableParent(s, req)
			if test == "revoked" {
				devices.open = nil
			}
			ok, press := l.VariableRoleAccess(parent)
			if test == "foreign" && (!ok || !press) {
				t.Fatal("foreign skill waived the press")
			}
			got := l.RunVariableRole(t.Context(), parent, t.TempDir(), []string{"client", "two words"}, []string{"ONE"})
			if test == "open" || test == "assignment" {
				if !ok || press || got.Output != "filtered" || p.runs != 1 || s.st.Hands {
					t.Fatalf("ordinary command %+v, access %v press %v", got, ok, press)
				}
			} else if p.opens != 0 || got.Code != "tool_refused" {
				t.Fatal("unexpected access")
			}
		})
	}
}

func TestVariableRegistryDoesNotRequireOrGrantNativeHands(t *testing.T) {
	w := Worker{cfg: Config{Personal: true, AssistantVariablesReady: func() bool { return true }, AssistantHandsReady: func(string, string) bool { return false }}}
	features := w.withAssistantHands([]string{loopv1.CapabilityWriteFence}, "gemini", "sdk")
	if !slices.Contains(features, loopv1.CapabilityVariables) || slices.Contains(features, loopv1.CapabilityHands) {
		t.Fatal("the isolated registry and native tools have different access requirements")
	}
	if len(w.withAssistantHands(nil, "gemini", "sdk")) != 0 {
		t.Fatal("unprotected transport gained registry access")
	}
	w.cfg.Personal = false
	if slices.Contains(w.withAssistantHands([]string{loopv1.CapabilityWriteFence}, "gemini", "sdk"), loopv1.CapabilityVariables) {
		t.Fatal("shared host announced a personal registry")
	}
}
