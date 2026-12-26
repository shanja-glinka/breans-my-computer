package hostworker

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/loopv1"
)

func handsFixture(t *testing.T) (*AssistantLoops, *loopSession, *loopServer, *setAccess) {
	t.Helper()
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, "loop-state"), 0o700); err != nil {
		t.Fatal(err)
	}
	devices := &setAccess{open: []string{"c1"}}
	l := NewAssistantLoops(AssistantLoopsConfig{Root: root, ComputerHome: t.TempDir(), Devices: devices})
	l.ctx = t.Context()
	srv := &loopServer{hands: true}
	in := &loopInput{
		Args: loopv1.InputArgs{
			Manifest: loopv1.Manifest{Hands: true, WebSearch: true},
			Input:    loopv1.Input{CommandID: "owner"},
		},
		Given: true, Status: loopv1.StatusDelivered, TurnID: "turn", Taken: time.Now(),
	}
	s := &loopSession{
		key: "session", server: srv,
		st: loopState{
			ThreadID: "thread", Executor: "claude", ActiveTurn: "turn", TurnInputs: []string{"owner"}, ConversationID: "c1",
			Inputs: map[string]*loopInput{"owner": in}, OwnWordsThread: "thread",
			handsState: handsState{Hands: true, HandsWord: "owner"},
		},
	}
	l.sessions[s.key], l.threads[s.st.ThreadID] = s, s
	return l, s, srv, devices
}

func TestHandsApprovalOrder(t *testing.T) {
	tests := []struct {
		name, class, want string
		prepare           func(*AssistantLoops, *loopSession, *setAccess)
	}{
		{"ended wins", "unknown", loopv1.HandsTurnOver, func(_ *AssistantLoops, s *loopSession, _ *setAccess) { s.st.ActiveTurn = "" }},
		{"unknown wins", "unknown", loopv1.HandsUnknownTool, func(_ *AssistantLoops, s *loopSession, _ *setAccess) { s.st.HandsStop = loopv1.HandsAccessClosed }},
		{"provider search without device", "web_search", "", func(_ *AssistantLoops, _ *loopSession, a *setAccess) { a.open = nil }},
		{"provider search disabled", "web_search", loopv1.HandsNotAsked, func(_ *AssistantLoops, s *loopSession, _ *setAccess) {
			s.st.Inputs["owner"].Args.Manifest.WebSearch = false
		}},
		{"closed while stopping", "command", loopv1.HandsAccessClosed, func(_ *AssistantLoops, s *loopSession, _ *setAccess) { s.st.HandsStop = loopv1.HandsAccessClosed }},
		{"stopping", "files", loopv1.HandsStopping, func(_ *AssistantLoops, s *loopSession, _ *setAccess) { s.st.HandsStop = handsOwnerStop }},
		{"Telegram", "command", loopv1.HandsNotAsked, func(_ *AssistantLoops, s *loopSession, _ *setAccess) {
			s.st.Inputs["owner"].Args.Input.TelegramScope = "peer"
		}},
		{"foreign words", "files", loopv1.HandsForeignText, func(_ *AssistantLoops, s *loopSession, _ *setAccess) {
			s.st.HandsWord, s.st.HandsWhy = "", loopv1.HandsForeignText
		}},
		{"no instruction", "files", loopv1.HandsNotAsked, func(_ *AssistantLoops, s *loopSession, _ *setAccess) { s.st.HandsWord = "" }},
		{"files need device", "files", loopv1.HandsDeviceConsentRequired, func(_ *AssistantLoops, _ *loopSession, a *setAccess) { a.open = nil }},
		{"web page needs device", "web_page", loopv1.HandsDeviceConsentRequired, func(_ *AssistantLoops, _ *loopSession, a *setAccess) { a.open = nil }},
		{"command needs device", "command", loopv1.HandsDeviceConsentRequired, func(_ *AssistantLoops, _ *loopSession, a *setAccess) { a.open = nil }},
		{"save failed", "command", loopv1.HandsNotSaved, func(l *AssistantLoops, _ *loopSession, _ *setAccess) {
			l.syncState = func(*os.File) error { return errors.New("disk unavailable") }
		}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			l, s, srv, access := handsFixture(t)
			test.prepare(l, s, access)
			result := l.nativeCall(t.Context(), srv, ports.NativeCall{ThreadID: "thread", TurnID: "turn", CallID: "call", Class: test.class})
			if result.Code != test.want || result.Allow != (test.want == "") || s.st.TurnHands {
				t.Fatalf("verdict %+v, used %v, want %q", result, s.st.TurnHands, test.want)
			}
		})
	}
}

func TestHandsApprovalPersistsUseBeforeReturningAndKeepsTheOwnersWord(t *testing.T) {
	l, s, srv, _ := handsFixture(t)
	call := ports.NativeCall{ThreadID: "child", ParentThreadID: "thread", TurnID: "turn", CallID: "read", Class: "files"}
	if result := l.nativeCall(context.Background(), srv, call); !result.Allow {
		t.Fatalf("owner's subagent denied: %+v", result)
	}
	raw, err := os.ReadFile(filepath.Join(l.stateDir(), s.key+".json"))
	if err != nil {
		t.Fatal(err)
	}
	var saved loopState
	if err := json.Unmarshal(raw, &saved); err != nil {
		t.Fatal(err)
	}
	if !saved.TurnHands || saved.HandsWord != "owner" || saved.OwnWordsThread != "" || saved.ForeignTurn != "turn" {
		t.Fatalf("durable native use is missing: %+v", saved.handsState)
	}
	req, err := s.toolRequest(ports.ToolCall{Tool: loopv1.ToolAssignments, TurnID: "turn"}, []string{"owner"})
	if err != nil || !req.OwnWord || req.ReadForeignNow == nil || !*req.ReadForeignNow {
		t.Fatalf("assignment request = %+v, %v", req, err)
	}
}

func TestHandsSteerNeedsProviderDeliveryAfterForeignText(t *testing.T) {
	l, s, srv, _ := handsFixture(t)
	s.st.HandsWord, s.st.HandsWhy = "", loopv1.HandsForeignText
	s.st.Inputs["follow-up"] = &loopInput{
		Args:  loopv1.InputArgs{Manifest: loopv1.Manifest{Hands: true}, Input: loopv1.Input{CommandID: "follow-up"}},
		Given: true, handsSteer: "turn",
	}
	call := ports.NativeCall{ThreadID: "thread", TurnID: "turn", CallID: "read", Class: "files"}
	if result := l.nativeCall(t.Context(), srv, call); result.Code != loopv1.HandsForeignText {
		t.Fatalf("queued message opened the gate: %+v", result)
	}
	s.mu.Lock()
	l.confirmHandsSteer(s, ports.AgentEvent{ThreadID: "thread", TurnID: "turn", ClientMessageID: "follow-up"})
	s.mu.Unlock()
	if result := l.nativeCall(t.Context(), srv, call); !result.Allow {
		t.Fatalf("delivered owner's word did not open the gate: %+v", result)
	}
}
