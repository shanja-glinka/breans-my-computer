package modelapi

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"strings"

	gen "google.golang.org/genai/interactions"
	"google.golang.org/genai/interactions/models/components"
	gi "google.golang.org/genai/interactions/models/interactions"
	"google.golang.org/genai/interactions/models/operations"
	"google.golang.org/genai/interactions/retry"

	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
)

// GeminiImageModel is the distinct Gemini image generation model.
const GeminiImageModel = "gemini-nano-banana-3"

const geminiHost = "generativelanguage.googleapis.com"

func (e *Executor) gemini(key string, state *requestState, limit int) *gen.Interactions {
	return gen.New(
		gen.WithServerURL("https://"+geminiHost),
		gen.WithAPIVersion("v1beta"),
		gen.WithClient(e.client(geminiHost, "/v1beta/interactions", state, limit)),
		gen.WithSecurity(components.Security{APIKey: &key}),
		gen.WithRetryConfig(retry.Config{Strategy: "none"}),
	).Interactions
}

func geminiRequest(ctx context.Context, client *gen.Interactions, request gi.CreateModelInteraction, state *requestState) (*gi.Interaction, error) {
	out, err := client.Create(ctx, operations.CreateInteractionRequest{
		Body: operations.NewCreateInteractionRequestBody(request),
	}, operations.WithAutomaticContinuation(false))
	if err != nil {
		return nil, state.safeFailure()
	}
	if out == nil || out.Interaction == nil {
		if out != nil && out.InteractionSSEStreamEvent != nil {
			_ = out.InteractionSSEStreamEvent.Close()
		}
		return nil, errResponse
	}
	return out.Interaction, nil
}

func (e *Executor) runGemini(ctx context.Context, key, model string, turn ports.Turn, input []content, schema map[string]any, tools *toolSet, state *requestState, result *ports.TurnResult, usage *usageAccumulator) error {
	client := e.gemini(key, state, maxResponseBytes)
	parts := make([]gi.Content, 0, len(input))
	for _, p := range input {
		if p.mime == "" {
			parts = append(parts, gi.NewContent(gi.TextContent{Text: p.text}))
		} else {
			parts = append(parts, gi.NewContent(geminiImagePart(p)))
		}
	}
	history := []gi.Step{gi.NewStep(gi.UserInputStep{Content: parts})}
	request := gi.CreateModelInteraction{
		Model: gi.Model(model), SystemInstruction: &turn.SystemPrompt,
		Store:            new(false),
		GenerationConfig: &gi.GenerationConfig{ThinkingLevel: geminiEffort(model, turn.Effort)},
	}
	for _, def := range tools.definitions() {
		request.Tools = append(request.Tools, gi.NewTool(gi.Function{Name: &def.name, Description: &def.description, Parameters: def.schema}))
	}
	if len(schema) > 0 {
		request.ResponseFormat = new(gi.NewCreateModelInteractionResponseFormat(gi.NewResponseFormat(gi.TextResponseFormat{
			MimeType: gi.TextResponseFormatMimeTypeApplicationJSON.ToPointer(), Schema: schema,
		})))
	}
	for round := 0; round <= maxToolRounds; round++ {
		request.Input = new(gi.NewInteractionsInput(history))
		request.GenerationConfig.MaxOutputTokens = new(maxTokens - int(usage.value.OutputTokens))
		out, err := geminiRequest(ctx, client, request, state)
		if err != nil {
			return err
		}
		recordGeminiUsage(usage, out.Usage)
		if out.Model != nil {
			result.ReportedModel = string(*out.Model)
		}
		calls := make([]toolCall, 0)
		for _, step := range out.Steps {
			if step.ModelOutputStep != nil && step.ModelOutputStep.Error != nil {
				return errResponse
			}
			if step.FunctionCallStep != nil {
				call := step.FunctionCallStep
				args, err := json.Marshal(call.Arguments)
				if err != nil {
					return errResponse
				}
				calls = append(calls, toolCall{id: call.ID, name: call.Name, arguments: args})
			}
		}
		text := value(out.GetOutputText())
		if strings.TrimSpace(text) != "" || len(calls) != 0 {
			state.output()
		}
		if len(calls) == 0 {
			if out.Status != gi.InteractionStatusCompleted || len(out.Errors) != 0 ||
				len(text) > turn.ProcessOutputLimit() || !state.allowSilence && strings.TrimSpace(text) == "" {
				return errResponse
			}
			result.RawText = text
			return nil
		}
		if round == maxToolRounds || usage.value.OutputTokens >= maxTokens {
			return errBounds
		}
		if out.Status != gi.InteractionStatusRequiresAction && out.Status != gi.InteractionStatusCompleted {
			return errResponse
		}
		outputs, err := tools.invoke(ctx, calls)
		if err != nil {
			return err
		}
		// Replay all provider steps, including opaque thought signatures, only to the same API.
		history = append(history, out.Steps...)
		for i, response := range outputs {
			call := calls[i]
			history = append(history, gi.NewStep(gi.FunctionResultStep{
				CallID: call.id, Name: &call.name, IsError: &response.failed,
				Result: gi.NewFunctionResultStepResultUnion(geminiToolContent(response.parts)),
			}))
		}
	}
	return errBounds
}

func geminiEffort(model, effort string) *gi.ThinkingLevel {
	switch effort {
	case "", "default":
		return nil
	case "minimal", "low":
		return gi.ThinkingLevelLow.ToPointer()
	case "medium":
		return gi.ThinkingLevelMedium.ToPointer()
	case "xhigh", "max":
		if model == "gemini-4-neon" {
			return gi.ThinkingLevelXhigh.ToPointer()
		}
		return gi.ThinkingLevelHigh.ToPointer()
	default:
		return gi.ThinkingLevelHigh.ToPointer()
	}
}

func geminiToolContent(parts []content) []gi.FunctionResultSubcontent {
	out := make([]gi.FunctionResultSubcontent, 0, len(parts))
	for _, p := range parts {
		if p.mime == "" {
			out = append(out, gi.NewFunctionResultSubcontent(gi.TextContent{Text: p.text}))
		} else {
			out = append(out, gi.NewFunctionResultSubcontent(geminiImagePart(p)))
		}
	}
	return out
}

func geminiImagePart(part content) gi.ImageContent {
	mime := gi.ImageContentMimeType(part.mime)
	data := base64.StdEncoding.EncodeToString(part.data)
	return gi.ImageContent{Data: &data, MimeType: &mime}
}

func recordGeminiUsage(u *usageAccumulator, reported *gi.Usage) {
	if reported == nil || reported.TotalInputTokens == nil || reported.TotalOutputTokens == nil {
		u.add(0, 0, 0, false)
		return
	}
	input := min(max(0, value(reported.GetTotalInputTokens())), 4_000_000)
	cached := min(max(0, value(reported.GetTotalCachedTokens())), input)
	output := min(max(0, value(reported.GetTotalOutputTokens())), 4_000_000)
	thoughts := min(max(0, value(reported.GetTotalThoughtTokens())), 4_000_000)
	u.add(int64(input), int64(cached), int64(output+thoughts), true)
}
