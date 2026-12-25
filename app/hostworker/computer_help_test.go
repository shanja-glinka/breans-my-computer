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

func TestComputerHelpHostFillsProofAndSignalsEachNeedOnce(t *testing.T) {
	link := &recordingHelpLink{}
	invoke := helpOnce(link, personalv1.HelpHostRequest{AttemptID: "host-owned-attempt", Fence: 17})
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

func TestSystemSignalResumeCannotFallBackToAFreshHostSession(t *testing.T) {
	manager := &WorkSessions{cfg: WorkSessionsConfig{OwnLogin: true, Principals: []ports.PrincipalInfo{{ID: "p", Executors: []string{"codex"}}}}, devices: everyAccess{}}
	args := ws1.StartArgs{Computer: true, ConversationID: "c1", SignalOnly: true, SessionID: "session", Key: strings.Repeat("a", 32), Executor: "codex", Profile: orch.WorkProfileWrite, ResumeNativeID: uuid.NewString()}
	if reason := manager.start(context.Background(), "p", args); reason != "signal_resume_unavailable" {
		t.Fatalf("signal without journal took a fresh fallback: %s", reason)
	}
	manager.cfg.Journals = missingHelpJournal{}
	if reason := manager.start(context.Background(), "p", args); reason != "signal_resume_unavailable" {
		t.Fatalf("missing journal took a fresh fallback: %s", reason)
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
