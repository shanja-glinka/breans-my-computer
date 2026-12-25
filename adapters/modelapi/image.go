package modelapi

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
	"time"

	gi "google.golang.org/genai/interactions/models/interactions"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/attachment"
	orch "github.com/shanja-glinka/agent-threads/services/main/internal/domain/orchestration"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
)

var _ ports.NativeImageExecutor = (*Executor)(nil)

// GenerateNativeImage uses only the selected turn's key and the admitted image prompt.
func (e *Executor) GenerateNativeImage(ctx context.Context, turn ports.Turn, prompt string) (ports.TurnResult, error) {
	key := e.key(turn)
	if key == "" {
		return ports.TurnResult{}, notStarted(errCredentials)
	}
	if _, ok := e.model(turn.Model); !ok || turn.LoginBind != "" {
		return ports.TurnResult{}, notStarted(errors.New("native model API image generation is unavailable"))
	}
	turn.ImagePrompt = prompt
	return e.runImage(ctx, turn, key)
}

func (e *Executor) runImage(ctx context.Context, turn ports.Turn, key string) (ports.TurnResult, error) {
	prompt := strings.TrimSpace(turn.ImagePrompt)
	if e.cfg.Provider != "gemini" || prompt == "" || len(prompt) > 16<<10 {
		return ports.TurnResult{}, notStarted(errors.New("native model API image generation is unavailable"))
	}
	started := time.Now()
	ctx, cancel := context.WithTimeout(ctx, turnTimeout(turn))
	defer cancel()
	state := &requestState{lifecycle: turn.Lifecycle}
	client := e.gemini(key, state, maxResponseBytes)
	out, err := geminiRequest(ctx, client, gi.CreateModelInteraction{
		Model:             gi.Model(GeminiImageModel),
		Input:             new(gi.NewInteractionsInput(prompt)),
		SystemInstruction: new("Return one still image for the input."),
		Store:             new(false),
		GenerationConfig:  &gi.GenerationConfig{ThinkingLevel: gi.ThinkingLevelMinimal.ToPointer()},
		ResponseFormat: new(gi.NewCreateModelInteractionResponseFormat(gi.NewResponseFormat(gi.ImageResponseFormat{
			ImageSize: gi.ImageResponseFormatImageSizeOneK.ToPointer(),
			MimeType:  gi.ImageResponseFormatMimeTypeImageJpeg.ToPointer(),
			Delivery:  gi.ImageResponseFormatDeliveryInline.ToPointer(),
		}))),
	}, state)
	result := ports.TurnResult{
		Model: GeminiImageModel, Output: json.RawMessage("null"),
		DurationMS: time.Since(started).Milliseconds(),
	}
	if err != nil {
		if ctx.Err() != nil {
			err = ctx.Err()
		}
		if !state.started {
			err = notStarted(err)
		} else {
			result.Usage = &orch.Usage{Scope: orch.UsageTurnDelta, Model: GeminiImageModel, IncludesImageGeneration: true}
		}
		return result, err
	}
	result.ReportedModel = string(value(out.Model))
	usage := usageAccumulator{value: orch.Usage{Scope: orch.UsageTurnDelta, Model: GeminiImageModel, Complete: true, IncludesImageGeneration: true}}
	recordGeminiUsage(&usage, out.Usage)
	// Even a successful image can have no token counts. Never price the enclosing
	// Work attempt as a plain text turn when its image receipt is incomplete.
	result.Usage = &usage.value
	if out.Status != gi.InteractionStatusCompleted || len(out.Errors) != 0 {
		return result, errResponse
	}
	var images int
	for _, step := range out.Steps {
		if step.ModelOutputStep == nil {
			continue
		}
		if step.ModelOutputStep.Error != nil {
			return result, errResponse
		}
		for _, part := range step.ModelOutputStep.Content {
			if part.ImageContent != nil {
				images++
			}
		}
	}
	if images > 1 {
		return result, errResponse
	}
	image := out.OutputImage
	if image == nil || !imageMIME(string(value(image.MimeType))) || image.Data == nil {
		return result, errResponse
	}
	state.output()
	data, err := base64.StdEncoding.Strict().DecodeString(*image.Data)
	if err != nil {
		return result, errResponse
	}
	result.GeneratedImage, err = attachment.NormalizeGeneratedImage(data, attachment.GeneratedImageLimit)
	if err != nil {
		return result, errResponse
	}
	return result, nil
}
