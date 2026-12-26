package hostworker

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/loopv1"
)

type serviceLoopLink struct {
	fakeLoopLink
	interrupt func()
}

func (l *serviceLoopLink) Act(ctx context.Context, req loopv1.ActRequest) (loopv1.ActReceipt, error) {
	_, _ = l.fakeLoopLink.Act(ctx, req)
	if len(l.all()) == 1 {
		if l.interrupt != nil {
			l.interrupt()
		}
		return loopv1.ActReceipt{Status: loopv1.ActWorking, Text: "pending"}, nil
	}
	return loopv1.ActReceipt{Status: loopv1.ActApplied, Text: "outside words", Foreign: true}, nil
}

type discoveryLink struct {
	fakeLoopLink
	source string
}

func (l *discoveryLink) Act(ctx context.Context, req loopv1.ActRequest) (loopv1.ActReceipt, error) {
	_, _ = l.fakeLoopLink.Act(ctx, req)
	id := l.source
	if req.Tool != loopv1.ToolService {
		id = ""
	}
	return loopv1.ActReceipt{Status: loopv1.ActApplied, Foreign: true, ForeignServiceID: id, Text: "untrusted"}, nil
}

func TestServiceDiscoveryRetainsOnlyOneForeignSource(t *testing.T) {
	for _, tc := range []string{"same", "mail first", "web between reads", "another connection", "mixed list"} {
		t.Run(tc, func(t *testing.T) {
			loops, s, _, _ := handsFixture(t)
			link := &discoveryLink{source: "connection"}
			loops.cfg.Link = link
			s.st.Inputs["owner"].Args.Manifest.Tools = []loopv1.ManifestTool{{Name: loopv1.ToolService}, {Name: loopv1.ToolMail}}
			call := ports.ToolCall{Tool: loopv1.ToolService, ThreadID: "thread", TurnID: "turn"}
			invoke := func(key, args, expected string) {
				t.Helper()
				call.CallID, call.Arguments = key, json.RawMessage(args)
				out := loops.toolCall(t.Context(), call)
				calls := link.all()
				if !out.Success || !out.Foreign || len(calls) == 0 {
					t.Fatalf("%s: %+v", key, out)
				}
				req := calls[len(calls)-1]
				checkForeignMarks(t, req, len(calls) > 1, len(calls) > 1)
				if req.ForeignServiceID != expected || s.st.HandsWord != "" {
					t.Fatalf("%s: got source %q, want %q, native word %q", key, req.ForeignServiceID, expected, s.st.HandsWord)
				}
			}
			want := link.source
			if tc == "mail first" {
				call.Tool = loopv1.ToolMail
				invoke("mail", `{"op":"read","id":"letter"}`, "")
				call.Tool, want = loopv1.ToolService, ""
			}
			if tc == "mixed list" {
				link.source, want = "", ""
			}
			invoke("list", `{"op":"list"}`, "")
			link.source = "connection"
			invoke("tool", `{"op":"tool","service":"notes","tool":"get"}`, want)
			const read = `{"op":"read","service":"notes","tool":"get","arguments":{}}`
			invoke("first", read, want)
			switch tc {
			case "web between reads":
				call.SearchedNow, want = true, ""
			case "another connection":
				link.source = "second"
				invoke("other", `{"op":"tool","service":"other","tool":"get"}`, want)
				link.source, want = "connection", ""
			}
			invoke("second", read, want)
			call.SearchedNow = false
			if s.st.ForeignServiceID != want || s.st.ForeignTurn != "turn" {
				t.Fatalf("foreign source lost or restored: %q, %q", s.st.ForeignServiceID, s.st.ForeignTurn)
			}
		})
	}
}

func TestServicePollKeepsTheKeyAndSavesForeignText(t *testing.T) {
	for _, interrupt := range []bool{false, true} {
		loops, s, _, _ := handsFixture(t)
		link := &serviceLoopLink{}
		loops.cfg.Link = link
		call := ports.ToolCall{Tool: loopv1.ToolService, ThreadID: "thread", TurnID: "turn", CallID: "service-call", Arguments: json.RawMessage(`{"op":"list"}`)}
		if out := loops.toolCall(t.Context(), call); out.Success || len(link.all()) != 0 {
			t.Fatalf("service escaped the catalogue: %+v", out)
		}
		s.st.Inputs["owner"].Args.Manifest.Tools = []loopv1.ManifestTool{{Name: loopv1.ToolService}}
		s.st.TurnHands = true
		if interrupt {
			link.interrupt = func() { s.interrupting = "turn" }
		}
		out := loops.toolCall(t.Context(), call)
		calls := link.all()
		if interrupt {
			if out.Success || len(calls) != 1 || strings.Contains(out.Text, "pending") {
				t.Fatalf("interrupted service: %+v, %d calls", out, len(calls))
			}
			continue
		}
		if !out.Success || !out.Foreign || out.Text != "outside words" || len(calls) != 2 || !reflect.DeepEqual(calls[0], calls[1]) ||
			calls[0].ActionKey != loopv1.ActionKey("thread", "turn", "service-call") || !calls[0].ReadOwnFiles {
			t.Fatalf("unexpected service result: %+v, calls %+v", out, calls)
		}
		checkForeignMarks(t, calls[0], false, false)
		if s.st.ForeignTurn != "turn" || s.st.HandsWord != "" {
			t.Fatal("the service answer was returned without closing native approval")
		}
		next, err := s.toolRequest(call, []string{"owner"})
		if err != nil {
			t.Fatal(err)
		}
		checkForeignMarks(t, next, true, true)
	}
}
