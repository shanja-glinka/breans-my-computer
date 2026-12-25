package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/clisupport"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/codexappserver"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/codexcli"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/fakecli"
)

const pilotCodexVersion = clisupport.CodexFrom

// newPilotCodex creates an executable that can only report its fixture version
// or start the JSON-RPC endpoint in the current test binary. The home supports
// the real app-server setup and contains one generated, inert credential file.
func newPilotCodex(t *testing.T, root string, runner processRunner) (bin string, env []string, probe *codexcli.Executor) {
	t.Helper()
	home, err := os.MkdirTemp(root, "pilot-codex-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.RemoveAll(home); err != nil {
			t.Error(err)
		}
	})
	if err := os.WriteFile(filepath.Join(home, "auth.json"), []byte(`{"fake":true}`), 0o600); err != nil {
		t.Fatal(err)
	}
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	bin = filepath.Join(home, "codex")
	const script = `#!/bin/sh
case "$1" in
    --version) printf 'codex-cli %s\n' "$BREANS_PILOT_CODEX_VERSION" ;;
    app-server) exec "$BREANS_PILOT_TEST_BINARY" -test.run '^TestPilotCodexAppServer$' -test.timeout=0 ;;
    *) exit 2 ;;
esac
`
	if err := os.WriteFile(bin, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	env = []string{"HOME=" + home, "CODEX_HOME=" + home, "LANG=C.UTF-8", "BREANS_PILOT_TEST_BINARY=" + binary, "BREANS_PILOT_CODEX_VERSION=" + pilotCodexVersion}
	return bin, env, codexcli.New(codexcli.Config{Bin: bin, Runner: runner, Env: env, OwnLogin: true})
}

type pilotRPCFrame map[string]any

// TestPilotCodexAppServer serves only the messages needed for one reply and one
// held turn. The held turn ends when this process receives turn/interrupt.
func TestPilotCodexAppServer(t *testing.T) {
	if os.Getenv("BREANS_PILOT_TEST_BINARY") == "" {
		t.Skip("subprocess of the pilot provider fixture")
	}
	ctx, cancel := signal.NotifyContext(t.Context(), syscall.SIGTERM)
	defer cancel()
	go func() {
		<-ctx.Done()
		_ = os.Stdin.Close()
	}()

	in, out := json.NewDecoder(os.Stdin), json.NewEncoder(os.Stdout)
	write := func(frame pilotRPCFrame) {
		if err := out.Encode(frame); err != nil {
			t.Fatal(err)
		}
	}
	reply := func(id json.RawMessage, result any) { write(pilotRPCFrame{"id": id, "result": result}) }
	notify := func(method string, params any) { write(pilotRPCFrame{"method": method, "params": params}) }
	threadID := fmt.Sprintf("pilot-thread-%d", os.Getpid())
	history := []pilotRPCFrame{}
	var active pilotRPCFrame
	notifyTurn := func(method string, turn pilotRPCFrame) {
		notify(method, pilotRPCFrame{"threadId": threadID, "turn": turn})
	}
	notifyItem := func(turnID string, item pilotRPCFrame) {
		notify("item/completed", pilotRPCFrame{"threadId": threadID, "turnId": turnID, "item": item})
	}
	for {
		var request struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
			Params struct {
				ThreadID            string                  `json:"threadId"`
				TurnID              string                  `json:"turnId"`
				ClientUserMessageID string                  `json:"clientUserMessageId"`
				Input               []struct{ Text string } `json:"input"`
			} `json:"params"`
		}
		if err := in.Decode(&request); err != nil {
			if errors.Is(err, io.EOF) || ctx.Err() != nil {
				return
			}
			t.Fatal(err)
		}
		switch request.Method {
		case "initialize":
			reply(request.ID, pilotRPCFrame{})
		case "initialized":
		case "thread/start", "thread/resume":
			reply(request.ID, pilotRPCFrame{"thread": pilotRPCFrame{"id": threadID}})
		case "thread/turns/list":
			reply(request.ID, pilotRPCFrame{"data": history})
		case "turn/start":
			params := request.Params
			if active != nil || params.ThreadID != threadID || len(params.Input) != 1 || params.ClientUserMessageID == "" {
				t.Fatal("unexpected pilot turn input")
			}
			turnID := fmt.Sprintf("pilot-turn-%d", len(history)+1)
			message := pilotRPCFrame{"type": "userMessage", "id": turnID + "-user", "clientId": params.ClientUserMessageID}
			turn := pilotRPCFrame{"id": turnID, "status": "inProgress", "items": []pilotRPCFrame{message}}
			history = append(history, turn)
			reply(request.ID, pilotRPCFrame{"turn": turn})
			notifyTurn("turn/started", turn)
			notifyItem(turnID, message)
			// The composer escapes the literal brackets in the persisted Markdown body.
			prompt := strings.ReplaceAll(params.Input[0].Text, `\[fake:timeout\]`, "[fake:timeout]")
			if fakecli.ParseMarkers(prompt).Timeout {
				active = turn
				continue
			}
			notifyItem(turnID, pilotRPCFrame{"type": "agentMessage", "id": turnID + "-reply", "text": "Ответ fake codex"})
			notify("thread/tokenUsage/updated", pilotRPCFrame{"threadId": threadID, "turnId": turnID, "tokenUsage": pilotRPCFrame{"total": pilotRPCFrame{"inputTokens": len(history) * 10, "outputTokens": len(history) * 5}}})
			turn["status"] = "completed"
			notifyTurn("turn/completed", turn)
		case "turn/interrupt":
			if active == nil || request.Params.ThreadID != threadID || request.Params.TurnID != active["id"] {
				write(pilotRPCFrame{"id": request.ID, "error": pilotRPCFrame{"code": -32602, "message": "unexpected pilot interrupt"}})
				continue
			}
			reply(request.ID, pilotRPCFrame{})
			active["status"] = "interrupted"
			notifyTurn("turn/completed", active)
			active = nil
		default:
			write(pilotRPCFrame{"id": request.ID, "error": pilotRPCFrame{"code": -32601, "message": "unsupported pilot method: " + request.Method}})
		}
	}
}

func TestPilotCodexProviderLifecycle(t *testing.T) {
	root, runner := t.TempDir(), processRunner{}
	bin, env, probe := newPilotCodex(t, root, runner)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	launcher, err := codexappserver.NewLauncher(codexappserver.Config{Sessions: runner})
	if err != nil {
		t.Fatal(err)
	}
	spec, release, err := assistantServer(bin, runner, probe, filepath.Join(root, "assistant"), env)(ctx, "local-fake")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := release(); err != nil {
			t.Error(err)
		}
	})
	srv, err := launcher.Launch(ctx, spec)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := srv.Close(); err != nil {
			t.Error(err)
		}
	})
	if guarded, ok := srv.(interface{ SupportsProtectedWrites() bool }); !ok || !guarded.SupportsProtectedWrites() {
		t.Fatal("fixture did not start a deadline-capable app server")
	}
	thread, err := srv.StartThread(ctx, ports.ThreadSpec{Cwd: spec.Dir})
	if err != nil {
		t.Fatal(err)
	}
	await := func(kind ports.AgentEventKind, turn, value string) {
		t.Helper()
		for {
			select {
			case event, ok := <-srv.Events():
				if !ok {
					t.Fatal("pilot app server closed")
				}
				if event.Kind == kind && event.TurnID == turn && (event.Status == value || event.Text == value) {
					return
				}
			case <-ctx.Done():
				t.Fatalf("waiting for pilot app server event %s %q: %v", kind, value, ctx.Err())
			}
		}
	}
	turn, err := srv.StartTurn(ctx, thread, ports.TurnInput{Text: "подскажи план", ClientMessageID: "reply"})
	if err != nil {
		t.Fatal(err)
	}
	await(ports.AgentMessageCompleted, turn, "Ответ fake codex")
	await(ports.AgentTurnCompleted, turn, "completed")
	for _, input := range []ports.TurnInput{
		{Text: "[fake:timeout] долгая работа", ClientMessageID: "held-raw"},
		{Text: `@Помощник 26316 \[fake:timeout\] долгая работа`, ClientMessageID: "held-markdown"},
	} {
		held, err := srv.StartTurn(ctx, thread, input)
		if err != nil {
			t.Fatalf("start %s: %v", input.ClientMessageID, err)
		}
		await(ports.AgentTurnStarted, held, "")
		if err := srv.InterruptTurn(ctx, thread, held); err != nil {
			t.Fatalf("interrupt %s: %v", input.ClientMessageID, err)
		}
		await(ports.AgentTurnCompleted, held, "interrupted")
	}
	history, err := srv.UserMessages(ctx, thread)
	if err != nil || len(history) != 3 || history[0].TurnStatus != "completed" ||
		history[1].ClientMessageID != "held-raw" || history[1].TurnStatus != "interrupted" ||
		history[2].ClientMessageID != "held-markdown" || history[2].TurnStatus != "interrupted" {
		t.Fatalf("unexpected pilot turn history: %+v, %v", history, err)
	}
}
