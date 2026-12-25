package hostworker

import (
	"context"
	"encoding/json"
	"log/slog"
	"path/filepath"
	"testing"
	"time"

	orch "github.com/shanja-glinka/agent-threads/services/main/internal/domain/orchestration"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/toolv1"
	ws1 "github.com/shanja-glinka/agent-threads/services/main/internal/wire/worksessionv1"
)

type computerResumeRuntime struct {
	*extRuntime
	attached      bool
	barePrompt    bool
	ready         ports.InputReadiness
	starts, stops int
	typed         []string
}

func (r *computerResumeRuntime) Start(ctx context.Context, spec ports.WorkSessionSpec) error {
	r.starts++
	return r.extRuntime.Start(ctx, spec)
}

func (r *computerResumeRuntime) Stop(ctx context.Context, key string) error {
	r.stops++
	return r.extRuntime.Stop(ctx, key)
}

func (r *computerResumeRuntime) Readiness(context.Context, string) (ports.InputReadiness, error) {
	return r.ready, nil
}

func (*computerResumeRuntime) Pending(context.Context) (map[string]time.Time, error) { return nil, nil }

func (r *computerResumeRuntime) BarePrompt(_ context.Context, _, executor string) (bool, error) {
	return !r.attached && r.barePrompt && executor == executorCodex, nil
}

func (r *computerResumeRuntime) Type(_ context.Context, _ string, text []byte) error {
	r.typed = append(r.typed, string(text))
	return nil
}

type computerResumeJournals struct{ successionJournals }

func (computerResumeJournals) Supported(string, string) bool { return true }
func (computerResumeJournals) Version(string, string) string { return "test-version" }

type computerResumeLauncher struct {
	codexLauncher
	starts []ws1.StartArgs
}

func (l *computerResumeLauncher) Launch(args ws1.StartArgs, dir, home, journal string) (ports.InteractiveLaunch, error) {
	l.starts = append(l.starts, args)
	return l.codexLauncher.Launch(args, dir, home, journal)
}

func TestRestoredOwnerComputerInputResumesSameNativeSessionOnceBeforeTyping(t *testing.T) {
	t.Parallel()
	const (
		key       = "a1b2c3d4e5f6a7b8"
		workspace = "b1b2c3d4e5f6a7b8"
		nativeID  = "native-012345"
		principal = "laptop-codex"
		text      = "exact queued owner request"
	)
	runtime := &computerResumeRuntime{extRuntime: newExtRuntime(), ready: ports.InputReady, barePrompt: true}
	tools := &leftoverTools{}
	launcher := &computerResumeLauncher{}
	cfg := WorkSessionsConfig{
		Runtime: runtime, Launcher: launcher, Link: nilLink{}, Root: t.TempDir(), OwnLogin: true, ComputerHome: t.TempDir(), InputTimeout: time.Minute, QuestionGrace: time.Second,
		Env: []string{"HOME=/Users/owner"}, Principals: []ports.PrincipalInfo{{ID: principal, Executors: []string{executorCodex}}},
		WorkTools: tools, ToolLink: &identityWorkToolLink{},
		Journals: computerResumeJournals{successionJournals{path: filepath.Join(t.TempDir(), "known.jsonl")}},
	}
	newHost := func() *WorkSessions {
		t.Helper()
		m, err := NewWorkSessions(cfg, slog.New(slog.DiscardHandler))
		if err != nil {
			t.Fatal(err)
		}
		if err := m.load(); err != nil {
			t.Fatal(err)
		}
		m.UseDevices(everyAccess{})
		return m
	}
	first := newHost()
	start := ws1.StartArgs{
		SessionID: "session", Key: key, Workspace: workspace, Executor: executorCodex,
		Computer: true, ConversationID: "c1", Profile: orch.WorkProfileWrite, NewNativeID: nativeID,
	}
	if reason := first.start(t.Context(), principal, start); reason != "" {
		t.Fatalf("the first worker could not start the native session: %s", reason)
	}
	first.closeWorkTools()
	restored := newHost()
	t.Cleanup(restored.closeWorkTools)
	restored.restoreWorkTools(t.Context())
	a := ws1.InputArgs{
		SessionID: start.SessionID, Key: key, Workspace: workspace, Executor: executorCodex, ActorRole: "user",
		CredentialGeneration: 1, CommandID: "task-2", SourceMessageID: "source-2", Text: text,
		ToolScope:      &toolv1.WorkScopeRef{TaskID: "task-2", Digest: "sha256:scope", Deadline: time.Now().Add(time.Minute), InputBytes: int64(len(text))},
		ComputerResume: &ws1.ComputerInputResume{PrincipalID: principal, NativeID: nativeID, Model: "m", Effort: "medium"},
	}
	raw, err := json.Marshal(a)
	if err != nil {
		t.Fatal(err)
	}
	report := func(ports.HostCommandUpdate) {}
	restored.Handle(t.Context(), ports.HostCommand{ID: "input-2", Kind: ws1.CommandInput, PrincipalID: principal, Args: raw}, report)
	in := restored.inputs["input-2"]
	if in == nil || restored.workToolsReady(in) {
		t.Fatal("an adopted listener incorrectly accepted input before authentication")
	}

	runtime.attached = true
	restored.processInputs(t.Context())
	runtime.attached, runtime.ready = false, ports.InputBusy
	restored.processInputs(t.Context())
	if runtime.stops != 0 || len(runtime.typed) != 0 || in.Status != ws1.InputQueued || in.ResumeAttempted {
		t.Fatalf("an attached or busy terminal was touched: stops=%d typed=%d input=%+v", runtime.stops, len(runtime.typed), in)
	}
	runtime.ready, runtime.barePrompt = ports.InputReady, false
	restored.processInputs(t.Context())
	if runtime.stops != 0 || runtime.starts != 1 || len(runtime.typed) != 0 || in.Status != ws1.InputQueued || in.ResumeAttempted {
		t.Fatalf("an ordinarily ready terminal with a draft was touched: stops=%d starts=%d typed=%d input=%+v", runtime.stops, runtime.starts, len(runtime.typed), in)
	}
	runtime.barePrompt = true
	restored.processInputs(t.Context())
	if runtime.stops != 1 || runtime.starts != 2 || len(runtime.typed) != 0 || !in.ResumeAttempted || in.Status != ws1.InputQueued {
		t.Fatalf("restored input was not fenced through one relaunch: stops=%d starts=%d typed=%d input=%+v", runtime.stops, runtime.starts, len(runtime.typed), in)
	}
	resumed := launcher.starts[1]
	if resumed.ResumeNativeID != nativeID || resumed.SessionID != start.SessionID || resumed.Key != key || resumed.Workspace != workspace ||
		resumed.NewNativeID != "" || !resumed.SignalOnly || !resumed.RequireProductMCP || resumed.ProductMCPAddress == "" {
		t.Fatalf("wrong native history or missing configured product transport: id=%q session=%q", resumed.ResumeNativeID, resumed.SessionID)
	}
	restored.processInputs(t.Context())
	if runtime.stops != 1 || len(runtime.typed) != 1 || runtime.typed[0] != text || in.Status != ws1.InputTyped {
		t.Fatalf("same input was not typed exactly once after recovery: stops=%d typed=%d status=%s", runtime.stops, len(runtime.typed), in.Status)
	}
}
