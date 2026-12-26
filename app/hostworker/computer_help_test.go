package hostworker

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	orch "github.com/shanja-glinka/agent-threads/services/main/internal/domain/orchestration"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/personalv1"
	ws1 "github.com/shanja-glinka/agent-threads/services/main/internal/wire/worksessionv1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workskillv1"
)

type recordingHelpLink struct {
	calls int
	proof personalv1.HelpHostRequest
}

func (l *recordingHelpLink) ComputerHelp(_ context.Context, p personalv1.HelpHostRequest) (personalv1.HelpRaiseResponse, error) {
	l.calls++
	l.proof = p
	return personalv1.HelpRaiseResponse{Outcome: "created"}, nil
}

func TestComputerHelpRoleAndSkillRequireThePrivateLead(t *testing.T) {
	for _, lead := range []bool{false, true} {
		calls := 0
		invoke := helpOnce(helpLinkFunc(func() string { calls++; return personalv1.HelpTaskOffered }), personalv1.HelpHostRequest{AttemptID: "a"}, lead)
		for _, need := range []string{personalv1.NeedRole, personalv1.NeedSkill, personalv1.NeedRole} {
			got, err := invoke(t.Context(), personalv1.HelpCall{Need: need, Diagnosis: "Missing expertise", Instruction: "Check invoices"})
			if err != nil || (got.Outcome == personalv1.HelpTaskOffered) != lead {
				t.Fatalf("lead=%t: %+v, %v", lead, got, err)
			}
		}
		if lead && calls != 2 || !lead && calls != 0 {
			t.Fatalf("lead=%t: got %d calls", lead, calls)
		}
	}
}

func TestComputerHelpHostFillsProofAndSignalsEachNeedOnce(t *testing.T) {
	link := &recordingHelpLink{}
	invoke := helpOnce(link, personalv1.HelpHostRequest{AttemptID: "host-owned-attempt", Fence: 17}, false)
	for range 2 {
		if _, err := invoke(context.Background(), personalv1.HelpCall{Need: "cli_missing", Diagnosis: "blocked", Instruction: "quoted"}); err != nil {
			t.Fatal(err)
		}
	}
	if link.calls != 1 || link.proof.AttemptID != "host-owned-attempt" || link.proof.Fence != 17 || link.proof.InputID != "" {
		t.Fatal("model changed proof or repeated the signal")
	}
	if _, err := invoke(context.Background(), personalv1.HelpCall{Need: "provider_login", Diagnosis: "login", Instruction: "explain"}); err != nil {
		t.Fatal(err)
	}
	if link.calls != 2 {
		t.Fatal("distinct need was lost")
	}
}

// A request whose words were not acceptable showed the owner nothing, so the same turn may correct them; an offered one is asked once.
func TestComputerHelpTaskMayCorrectItsWords(t *testing.T) {
	calls := 0
	outcomes := []string{personalv1.HelpTaskText, personalv1.HelpTaskOffered}
	invoke := helpOnce(helpLinkFunc(func() string { calls++; return outcomes[min(calls, len(outcomes))-1] }), personalv1.HelpHostRequest{AttemptID: "a"}, true)
	for i, want := range []string{personalv1.HelpTaskText, personalv1.HelpTaskOffered, personalv1.HelpTaskOffered} {
		if out, err := invoke(t.Context(), personalv1.HelpCall{Need: personalv1.NeedTask, Diagnosis: "t", Instruction: "i"}); err != nil || out.Outcome != want {
			t.Fatalf("call %d: %+v, %v", i, out, err)
		}
	}
	if calls != 2 {
		t.Fatalf("%d signals", calls)
	}
	ref := func(lead, personal bool) ports.Payload {
		return ports.Payload{WorkAttempt: &workskillv1.AttemptRef{WorkID: "w", Lead: lead, Personal: personal}}
	}
	if !leadsWork(ref(true, true)) || leadsWork(ref(true, false)) || leadsWork(ref(false, true)) || leadsWork(ports.Payload{}) {
		t.Fatal("a turn that may not offer a request does")
	}
}

type helpLinkFunc func() string

func (f helpLinkFunc) ComputerHelp(context.Context, personalv1.HelpHostRequest) (personalv1.HelpRaiseResponse, error) {
	return personalv1.HelpRaiseResponse{Outcome: f()}, nil
}

// A signal once resumed the terminal session of the computer's agent; the agent answers in the assistant loop now, so no such start is taken,
// whatever it names (D-237).
func TestSignalStartIsRefusedWhateverItNames(t *testing.T) {
	manager := &WorkSessions{cfg: WorkSessionsConfig{OwnLogin: true, Principals: []ports.PrincipalInfo{{ID: "p", Executors: []string{"codex"}}}}, devices: everyAccess{}}
	args := ws1.StartArgs{Computer: true, ConversationID: "c1", SignalOnly: true, SessionID: "session", Key: strings.Repeat("a", 32), Executor: "codex", Profile: orch.WorkProfileWrite, ResumeNativeID: uuid.NewString()}
	if reason := manager.start(context.Background(), "p", args); reason != "signal_session_denied" {
		t.Fatalf("signal without journal: %s", reason)
	}
	manager.cfg.Journals = missingHelpJournal{}
	if reason := manager.start(context.Background(), "p", args); reason != "signal_session_denied" {
		t.Fatalf("signal with a missing journal: %s", reason)
	}
	args.ResumeNativeID = ""
	if reason := manager.start(context.Background(), "p", args); reason != "signal_session_denied" {
		t.Fatalf("signal without existing native session accepted: %s", reason)
	}
}

// missingHelpJournal models a host whose journal reader exists but cannot find this native session.
type missingHelpJournal struct{ ports.SessionJournals }

func (missingHelpJournal) Dir(string) string { return "sessions" }
func (missingHelpJournal) Find(string, string, string) (string, error) {
	return "", errors.New("missing native journal")
}

// supportedHelpJournal reaches advance's shell/fresh decision without a real native journal.
type supportedHelpJournal struct{ missingHelpJournal }

func (supportedHelpJournal) Supported(string, string) bool { return true }
func (supportedHelpJournal) Version(string, string) string { return "verified" }

func TestSystemSignalCannotFreshRestartAnOwnerResumedSessionBeforeTyping(t *testing.T) {
	m, _ := startManager(t)
	runtime := &interleavedRuntime{live: true}
	m.cfg.Runtime = runtime
	m.cfg.Journals = supportedHelpJournal{}
	const key = "a1b2c3d4e5f6a7b8"
	m.starts[key] = startArgs{args: ws1.StartArgs{Computer: true, SignalOnly: false, SessionID: "s", Key: key, Executor: "codex", Profile: orch.WorkProfileWrite, ResumeNativeID: "native"}, principal: "laptop-codex"}
	m.keys[key] = &keyState{Key: key, Principal: "laptop-codex", Workspace: key, Executor: "codex", NativeID: "native", Resume: true, Typed: false, Started: time.Now().UnixMilli()}
	in := &hostInput{Args: ws1.InputArgs{Key: key, Executor: "codex", ActorRole: "system_signal"}, Status: ws1.InputQueued, Created: time.Now()}
	m.advance(t.Context(), in, orch.LiveWorkSession{Key: key, Alive: true, Phase: orch.WorkPhaseShell}, true, nil, nil)
	if runtime.starts != 0 || runtime.stops != 0 {
		t.Fatal("signal restarted the non-SignalOnly owner resume")
	}
	if in.Status != ws1.InputUndelivered || in.Reason != "session_shell" {
		t.Fatalf("signal reached typing: %+v", in)
	}
}
