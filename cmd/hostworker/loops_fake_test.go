package main

import (
	"context"
	"encoding/json"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/clisupport"
	"github.com/shanja-glinka/agent-threads/services/main/internal/platform/config"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/loopv1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/fakecli"
)

// actRecorder is the product side of the loop: it admits every write and keeps the actions.
type actRecorder struct {
	sdkBarrier
	acts chan loopv1.ActRequest
}

func (r actRecorder) Act(_ context.Context, in loopv1.ActRequest) (loopv1.ActReceipt, error) {
	r.acts <- in
	return loopv1.ActReceipt{Status: loopv1.ActApplied, Text: "ok"}, nil
}

// The rehearsal of a release proves the way of a reminder and a file only while the stand-in model goes through the real host loop and its
// tools; a real host never gets this model.
func TestFakeHostAnswersThroughTheHostLoop(t *testing.T) {
	if fakeLoopOn(config.HostWorkerConfig{Fake: true, PersonalKeyRoot: "/keys"}) || fakeLoopOn(config.HostWorkerConfig{}) {
		t.Fatal("the stand-in conversation is on for another host")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	executors := map[string]ports.CLIExecutor{"codex": fakecli.New("codex", 0)}
	link := actRecorder{acts: make(chan loopv1.ActRequest, 8)}
	var mu sync.Mutex
	last := map[string]loopv1.InputResult{}
	loops := newFakeAssistantLoops(executors, t.TempDir(), link, nil, func(_ context.Context, id string, u ports.HostCommandUpdate) error {
		var report loopv1.InputResult
		if err := json.Unmarshal(u.Result, &report); err != nil {
			return err
		}
		mu.Lock()
		defer mu.Unlock()
		last[id] = report
		return nil
	}, slog.New(slog.DiscardHandler))
	if caps, err := executors["codex"].Probe(ctx); err != nil || !clisupport.AppServer("codex", caps.CLIVersion) || !loops.Serves("codex") || !loops.SupportsWriteFence("codex") {
		t.Fatal("the stand-in host does not announce the live conversation")
	}
	if err := loops.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer func() { cancel(); _ = loops.Close() }()
	for id, text := range map[string]string{
		"remind": "[3] Owner: remind me [fake:remind=1]\n",
		"file":   "[1] Owner: a list please [fake:file=x]\n",
		"plan":   "[2] Owner: earlier words\n\nYour own plan woke this assignment: {}",
	} {
		claim := sdkClaim(t, id, false)
		var args loopv1.InputArgs
		if err := json.Unmarshal(claim.Args, &args); err != nil {
			t.Fatal(err)
		}
		args.Input.Text, args.Manifest.Executor = text, "codex"
		var err error
		if args.Manifest.Digest, err = args.Manifest.ComputeDigest(); err != nil {
			t.Fatal(err)
		}
		if claim.Args, err = json.Marshal(args); err != nil {
			t.Fatal(err)
		}
		claim.PrincipalID = "host-fake"
		loops.Handle(ctx, claim, func(u ports.HostCommandUpdate) { t.Errorf("%s refused at once: %s", id, u.Reason) })
	}
	done := func() bool {
		mu.Lock()
		defer mu.Unlock()
		return last["remind"].Status == loopv1.StatusDone && last["file"].Status == loopv1.StatusDone && last["plan"].Status == loopv1.StatusDone
	}
	for !done() {
		select {
		case <-ctx.Done():
			t.Fatal("the turns did not finish")
		case <-time.After(10 * time.Millisecond):
		}
	}
	close(link.acts)
	seen := map[string][]string{}
	for act := range link.acts {
		seen[act.ConversationID] = append(seen[act.ConversationID], act.Tool)
		switch {
		case act.Tool == loopv1.ToolAssignments && !strings.Contains(string(act.Arguments), `"afterMinutes":1`):
			t.Errorf("wrong reminder: %s", act.Arguments)
		case act.Tool == loopv1.ToolSay && act.ConversationID == "conv-file" && len(act.Arguments) < 16000:
			t.Errorf("the text of the file fits one message: %d bytes", len(act.Arguments))
		}
	}
	if got := strings.Join(seen["conv-remind"], ","); got != "assignments,say" {
		t.Errorf("reminder tools: %s", got)
	}
	if got := strings.Join(seen["conv-file"], ","); got != "say" {
		t.Errorf("file tools: %s", got)
	}
	if got := seen["conv-plan"]; len(got) != 0 {
		t.Errorf("a plan nobody wrote was answered: %v", got)
	}
}
