//go:build livecodex

package main

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/loopv1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/toolv1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/codexappserver"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/codexcli"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/richcheckmcp"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/hostworker"
)

type liveLink struct {
	mu   sync.Mutex
	acts []loopv1.ActRequest
}

func (l *liveLink) Act(_ context.Context, in loopv1.ActRequest) (loopv1.ActReceipt, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.acts = append(l.acts, in)
	return loopv1.ActReceipt{Status: loopv1.ActApplied, Text: "sent"}, nil
}

// Write allows the write of the live check.
func (l *liveLink) Write(_ context.Context, req loopv1.WriteRequest) (loopv1.WriteResponse, error) {
	return liveWrite(req)
}

// Read refuses every read: the live check serves no text read tool.
func (l *liveLink) Read(context.Context, loopv1.ReadRequest) (toolv1.Response, error) {
	return toolv1.Response{}, errors.New("live check serves no reads")
}

func (l *liveLink) says() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	var out []string
	for _, a := range l.acts {
		if a.Tool == loopv1.ToolSay {
			var s loopv1.SayArgs
			_ = json.Unmarshal(a.Arguments, &s)
			out = append(out, a.ActionKey+" | "+s.Text)
		}
	}
	return out
}

// TestLiveAssistantSessionOnCodex runs the assistant runtime on the real Codex app-server of this computer (go test -tags livecodex):
// the agent answers through say, and an input sent while it works joins the running turn.
func TestLiveAssistantSessionOnCodex(t *testing.T) {
	bin := os.Getenv("LIVE_CODEX_BIN")
	if bin == "" {
		bin = "codex"
	}
	runner := processRunner{}
	launcher, err := codexappserver.NewLauncher(codexappserver.Config{Sessions: runner})
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	env := []string{"PATH=" + os.Getenv("PATH"), "HOME=" + ownerHome, "LANG=C.UTF-8"}
	link := &liveLink{}
	var mu sync.Mutex
	status := map[string]string{}
	loops := hostworker.NewAssistantLoops(hostworker.AssistantLoopsConfig{
		Launcher: launcher, Server: assistantServer(bin, runner, codexcli.New(codexcli.Config{Bin: bin, Runner: runner, Env: env, OwnLogin: true}), root+"/home", env), Link: link, WriteFence: func(string) bool { return true }, Check: richcheckmcp.Remarks, Root: root,
		Report: func(_ context.Context, id string, u ports.HostCommandUpdate) error {
			var r loopv1.InputResult
			_ = json.Unmarshal(u.Result, &r)
			mu.Lock()
			status[id] = r.Status
			mu.Unlock()
			t.Logf("report %s %s %s", id, r.Status, r.Reason)
			return nil
		},
		Log: slog.New(slog.DiscardHandler),
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer func() { cancel(); _ = loops.Close() }()
	if err := loops.Start(ctx); err != nil {
		t.Fatal(err)
	}
	prompt := "Ты ассистент владельца. Люди видят только то, что ты отправишь инструментом say. Отвечай по-русски, коротко."
	send := func(id string, seq int64, text string) {
		raw, _ := json.Marshal(liveInputArgs(id, seq, text, prompt, "codex", "model"))
		loops.Handle(ctx, ports.HostCommand{ID: id, Kind: loopv1.CommandInputTools, PrincipalID: "p", Args: raw}, func(u ports.HostCommandUpdate) { t.Errorf("refused %+v", u) })
	}
	get := func(id string) string { mu.Lock(); defer mu.Unlock(); return status[id] }
	wait := func(what string, cond func() bool) {
		deadline := time.Now().Add(150 * time.Second)
		for !cond() {
			if time.Now().After(deadline) {
				t.Fatalf("timeout: %s; says=%q", what, link.says())
			}
			time.Sleep(200 * time.Millisecond)
		}
	}
	start := time.Now()
	send("m1", 1, "[1] Владелец: Привет! Медленно, по одному в строке, перечисли через say двадцать столиц Европы, каждую отдельным вызовом say.")
	wait("m1 delivered", func() bool { return get("m1") == loopv1.StatusDelivered })
	t.Logf("delivered after %s", time.Since(start))
	wait("first say", func() bool { return len(link.says()) >= 1 })
	t.Logf("first say after %s", time.Since(start))
	send("m2", 2, "[2] Владелец (новое сообщение во время работы): Стоп, хватит столиц. Скажи через say одно слово: понял.")
	wait("m2 steered or delivered", func() bool { s := get("m2"); return s == loopv1.StatusSteered || s == loopv1.StatusDelivered })
	t.Logf("m2 = %s after %s", get("m2"), time.Since(start))
	wait("both done", func() bool { return get("m1") == loopv1.StatusDone && get("m2") == loopv1.StatusDone })
	says := link.says()
	t.Logf("done after %s, says=%d", time.Since(start), len(says))
	for _, s := range says {
		t.Log(s)
	}
	last := strings.ToLower(says[len(says)-1])
	if !strings.Contains(last, "понял") {
		t.Fatalf("the agent did not answer the message sent during the work: %q", says)
	}
}
