package hostworker

import (
	"context"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/clisupport"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/loopv1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/orchv1"
	ws1 "github.com/shanja-glinka/agent-threads/services/main/internal/wire/worksessionv1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workskillv1"
)

type demandProbe struct{ *registryProbe }

func (p demandProbe) List() ([]ws1.Variable, error) {
	return []ws1.Variable{{Name: clisupport.DemandKey}}, nil
}

func TestDemandUsesLiveVariablePermissionAndOptionalFolder(t *testing.T) {
	for _, test := range []string{"allowed", "closed", "foreign", "attachment", "input", "image", "helper file", "helper command", "files", "command", "wrong variables", "another command"} {
		t.Run(test, func(t *testing.T) {
			l, s, devices, p, call := registryTurn(t)
			req, err := s.toolRequest(call, []string{"owner"})
			if err != nil {
				t.Fatal(err)
			}
			req.Tool = loopv1.ToolComputerTask
			parent := &orchv1.LoopParent{TaskID: "owner", ActionKey: req.ActionKey, CallID: call.CallID, Workspace: true}
			ctx := t.Context()
			switch test {
			case "input":
				s.st.Inputs["owner"].Args.Input.Attachments = []loopv1.Attachment{{}}
				ctx = context.WithValue(ctx, variableApprovedKey{}, true)
			case "image":
				s.st.Inputs["owner"].Args.Input.Images = []string{"image"}
				ctx = context.WithValue(ctx, variableApprovedKey{}, true)
			case "attachment":
				s.markPrivateRead("turn")
				ctx = context.WithValue(ctx, variableApprovedKey{}, true)
			}
			l.rememberVariableParent(s, req)
			l.UseVariables(demandProbe{p}, func(_ context.Context, argv []string, _ string, values map[string]string, addresses []string) (string, error) {
				if len(addresses) != 1 || addresses[0] != "*" || len(values) != 1 || values[clisupport.DemandKey] == "" || argv[3] != "boots" {
					t.Fatal("wrong selection or input")
				}
				p.runs++
				return "filtered", nil
			})
			argv := []string{"workcore", "demand", "regions", "boots"}
			names := []string{clisupport.DemandKey, clisupport.DemandFolder}
			switch test {
			case "helper file", "helper command":
				reads := helperReads{folder: t.TempDir(), privateRead: func() { l.NoteHelperPrivateRead(parent) }}
				if test == "helper file" {
					reads.File("../private")
				} else {
					reads.Command("cat /private/example")
				}
				ctx = context.WithValue(ctx, variableApprovedKey{}, true)
			case "files", "command":
				if !l.nativeCall(ctx, s.server, ports.NativeCall{ThreadID: "thread", TurnID: "turn", CallID: "read", Class: test}).Allow {
					t.Fatal("expected an authorized native call")
				}
				ctx = context.WithValue(ctx, variableApprovedKey{}, true)
			case "closed":
				devices.open = nil
			case "foreign":
				s.markForeignTurn("turn")
			case "wrong variables":
				names[0] = "ANOTHER"
			case "another command":
				argv[1] = "project"
			}
			out := l.RunVariableRole(ctx, parent, t.TempDir(), argv, names)
			if test == "allowed" {
				if p.runs != 1 || out.Output != "filtered" {
					t.Fatal(out)
				}
			} else if out.Code != "tool_refused" || p.opens != 0 {
				t.Fatal(out)
			}
		})
	}
}

func TestDemandWorkReadRequiresBoundHistory(t *testing.T) {
	var seen string
	var fail error
	w := Worker{cfg: Config{NoteWorkRead: func(_ context.Context, id string) error {
		seen = id
		return fail
	}}}
	files := w.turnFiles()
	env := ports.Envelope{AttemptID: "host"}
	if files.allowRead(t.Context(), env) {
		t.Fatal("unbound read accepted")
	}
	env.Payload.WorkAttempt = &workskillv1.AttemptRef{ExecutionRequestID: "execution"}
	if !files.allowRead(t.Context(), env) || seen != "execution" {
		t.Fatal("read not bound to Work execution")
	}
	fail = context.Canceled
	if files.allowRead(t.Context(), env) {
		t.Fatal("read accepted without history")
	}
}
