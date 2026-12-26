package hostworker

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/providerlogins"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/loopv1"
)

type handsTreeServer struct {
	*fakeAgentServer
	unproved bool
	stops    int
}

func (s *handsTreeServer) EndTree(context.Context, time.Duration) error {
	s.stops++
	if s.unproved {
		return errors.New("a descendant is still alive")
	}
	return nil
}

func TestDevicesHandsNeedTreeProofBeforeEnded(t *testing.T) {
	l, s, srv, a := handsFixture(t)
	tree := &handsTreeServer{fakeAgentServer: newFakeAgentServer(), unproved: true}
	srv.srv, srv.handsSession = tree, s
	s.handsServers = []*loopServer{srv}
	s.st.TurnHands = true
	s.events = []loopEvent{{Kind: ports.AgentTurnCompleted, ThreadID: "thread", TurnID: "turn", Status: "interrupted"}}
	a.open, a.closed = nil, []string{"c1"}
	m, _ := consentSessions(t, a)
	m.UseAssistantHands(l)
	m.applyDevices(t.Context())
	l.applyEvents(s)
	if len(a.closed) != 1 || s.st.ActiveTurn == "" || !s.handsStopping {
		t.Fatalf("unproved tree was acknowledged: closed %v, active %q", a.closed, s.st.ActiveTurn)
	}
	tree.unproved = false
	m.applyDevices(t.Context())
	l.applyEvents(s)
	in := s.st.Inputs["owner"]
	if len(a.closed) != 0 || tree.stops != 2 || in.Check || in.Status != loopv1.StatusOutcomeUnknown ||
		in.Reason != loopv1.HandsAccessClosed || in.Hands == nil || !in.Hands.Used || !s.st.HandsCut {
		t.Fatalf("device close = %v, tree stops %d, input %+v", a.closed, tree.stops, in)
	}
}

func TestHandsProviderFailureCannotTryAnotherLogin(t *testing.T) {
	l, s, _, _ := handsFixture(t)
	s.st.TurnHands, s.resumed = true, true
	l.finishTurn(s, ports.AgentEvent{ThreadID: "thread", TurnID: "turn", Status: "failed", ErrorKind: ports.ErrorKindProgramEnded})
	in := s.st.Inputs["owner"]
	if in.Check || in.Status != loopv1.StatusOutcomeUnknown || in.Reason != "turn_cut" || in.Hands == nil || !in.Hands.Used {
		t.Fatalf("unconfirmed native action was not retained: %+v", in)
	}
}

type handsTreeLauncher struct{}

func (handsTreeLauncher) Launch(context.Context, ports.AgentServerSpec) (ports.AgentServer, error) {
	return &handsTreeServer{fakeAgentServer: newFakeAgentServer()}, nil
}

func TestHandsDedicatedServerDoesNotCloseTheOrdinaryConversation(t *testing.T) {
	l, owner, _, _ := handsFixture(t)
	l.cfg.Launcher = handsTreeLauncher{}
	l.cfg.Server = func(context.Context, string) (ports.AgentServerSpec, func() error, error) {
		return ports.AgentServerSpec{Bin: "/bin/ordinary"}, nil, nil
	}
	l.cfg.HandsServer = func(_ context.Context, executor, principal string, _ providerlogins.Login, _ bool) (ports.AgentServerSpec, func() error, error) {
		if executor != "codex" || principal != "owner" {
			t.Errorf("unexpected hands selection %s/%s", executor, principal)
		}
		return ports.AgentServerSpec{Bin: "/bin/hands", Dir: l.cfg.ComputerHome}, nil, nil
	}
	owner.principal, owner.st.ActiveTurn = "owner", ""
	ordinary := &loopSession{key: "ordinary", principal: "owner"}
	l.sessions[ordinary.key] = ordinary
	normal, err := l.serverForProfile(t.Context(), ordinary, "codex", true, &loopSetup{}, false)
	if err != nil {
		t.Fatal(err)
	}
	hands, err := l.serverForLogin(t.Context(), owner, "codex", true, &loopSetup{})
	if err != nil {
		t.Fatal(err)
	}
	if hands == normal || !hands.hands || normal.hands || !strings.HasSuffix(hands.key, "\x00hands\x00"+owner.key) {
		t.Fatalf("wrong server keys %q / %q", hands.key, normal.key)
	}
	if err := l.stopHands(t.Context(), owner, handsOwnerStop); err != nil {
		t.Fatal(err)
	}
	select {
	case <-normal.srv.Done():
		t.Fatal("stopping the hands closed the normal server")
	default:
	}
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
}
