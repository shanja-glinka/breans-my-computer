//go:build livecodex && liveimage

package main

import (
	"context"
	"encoding/json"
	"log/slog"
	"os"
	"testing"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/attachment"
	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/models"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/loopv1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/codexappserver"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/codexcli"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/hostworker"
)

// TestLiveAssistantImageOnCodex spends one image generation through the owner's Codex login.
// Only the test link receives the final action. Never forward it to a real conversation.
func TestLiveAssistantImageOnCodex(t *testing.T) {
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
	env := []string{"PATH=" + os.Getenv("PATH"), "HOME=" + ownerHome, "LANG=C.UTF-8", "TMPDIR=" + root}
	if home := os.Getenv("CODEX_HOME"); home != "" {
		env = append(env, "CODEX_HOME="+home)
	}
	probe := codexcli.New(codexcli.Config{Bin: bin, Runner: runner, Env: env, OwnLogin: true, NativeImages: nativeWorkImage(runner)})
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Minute)
	defer cancel()
	if err := liveAllowed(ctx, "codex", probe); err != nil {
		t.Fatal(err)
	}
	link := &liveLink{}
	done := make(chan loopv1.InputResult, 1)
	loops := hostworker.NewAssistantLoops(hostworker.AssistantLoopsConfig{
		Launcher: launcher, Server: assistantServer(bin, runner, probe, root+"/home", env), Link: link, Root: root,
		WriteFence: func(string) bool { return true },
		Log:        slog.New(slog.DiscardHandler),
		Report: func(_ context.Context, _ string, u ports.HostCommandUpdate) error {
			var result loopv1.InputResult
			if err := json.Unmarshal(u.Result, &result); err != nil {
				return err
			}
			if result.Status != "" && result.Status != loopv1.StatusQueued && result.Status != loopv1.StatusDelivered {
				select {
				case done <- result:
				default:
				}
			}
			return nil
		},
	})
	if err := loops.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer func() { cancel(); _ = loops.Close() }()
	const request = "Сгенерируй мне котика!"
	args := liveInputArgs("picture", 1, request, "Return the requested picture.", "codex", models.TestAstra)
	args.Input.ImagePrompt, args.Input.SourceMessageID, args.Input.SourceRevision = request, "message-1", 1
	args.Manifest.GenerateImages = true
	args.Manifest.Effort = "low"
	args.Manifest.Digest, err = args.Manifest.ComputeDigest()
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(args)
	if err != nil {
		t.Fatal(err)
	}
	loops.Handle(ctx, ports.HostCommand{ID: args.HostCommandID, Kind: loopv1.CommandInputTools, PrincipalID: "p", Args: raw}, func(u ports.HostCommandUpdate) { t.Fatalf("assistant rejected the image request: %s", u.Reason) })
	select {
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	case result := <-done:
		if result.Status != loopv1.StatusDone {
			t.Fatalf("image turn %s: %s", result.Status, result.Reason)
		}
	}
	link.mu.Lock()
	defer link.mu.Unlock()
	if len(link.acts) != 1 || !link.acts[0].IsGeneratedImageFinal() {
		t.Fatal("expected a single protected image action")
	}
	var body loopv1.PublishGeneratedImageArgs
	if json.Unmarshal(link.acts[0].Arguments, &body) != nil || !attachment.ValidGeneratedJPEG(body.JPEG, attachment.GeneratedImageLimit) {
		t.Fatal("assistant sent no valid JPEG")
	}
	t.Logf("protected image action, JPEG bytes=%d", len(body.JPEG))
}
