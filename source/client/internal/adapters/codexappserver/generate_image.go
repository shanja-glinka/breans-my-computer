package codexappserver

import (
	"context"
	"errors"

	orch "github.com/shanja-glinka/agent-threads/services/main/internal/domain/orchestration"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
)

// GenerateImage starts one isolated text-to-image thread and returns its provider artifact and observed token usage.
func GenerateImage(ctx context.Context, launcher *Launcher, spec ports.AgentServerSpec, model, effort, prompt string) (out ports.TurnResult, err error) {
	srv, err := launcher.Launch(ctx, spec)
	if err != nil {
		return out, err
	}
	defer func() { err = errors.Join(err, srv.Close()) }()
	thread, err := srv.StartThread(ctx, ports.ThreadSpec{
		Cwd: spec.Dir, Model: model, Effort: effort, ApprovalPolicy: "never", Ephemeral: true,
		BaseInstructions: "Call the built-in image generation tool exactly once using the current person's request. Ask for one static image. End after this call. If generation is unavailable, do not use another tool.",
		Config:           map[string]any{"web_search": "disabled"}, GenerateImages: true,
	})
	if err != nil {
		return out, err
	}
	turn, err := srv.StartTurn(ctx, thread, ports.TurnInput{Text: prompt, ImagePrompt: prompt})
	if err != nil {
		return out, err
	}
	for {
		select {
		case <-ctx.Done():
			return out, ctx.Err()
		case ev, ok := <-srv.Events():
			if !ok {
				return out, ports.ErrServerExited
			}
			if ev.ThreadID != thread || ev.TurnID != "" && ev.TurnID != turn {
				continue
			}
			switch ev.Kind {
			case ports.AgentImageCompleted:
				out.GeneratedImage = ev.Image
			case ports.AgentTokenUsage:
				if ev.Usage != nil {
					out.Usage = &orch.Usage{
						Scope: orch.UsageTurnDelta, Model: model,
						InputTokens:  max(0, ev.Usage.InputTokens),
						CachedTokens: max(0, ev.Usage.CachedInputTokens), OutputTokens: max(0, ev.Usage.OutputTokens),
					}
				}
			case ports.AgentTurnCompleted:
				if ev.Status != "completed" || len(out.GeneratedImage) == 0 {
					return out, errors.New("native Codex image generation did not return an artifact")
				}
				if out.Usage != nil {
					out.Usage.Complete = true
				}
				return out, nil
			}
		}
	}
}
