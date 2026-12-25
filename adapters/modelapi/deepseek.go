package modelapi

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"strings"

	"github.com/openai/openai-go/v3"
	"github.com/openai/openai-go/v3/option"
	"github.com/openai/openai-go/v3/packages/param"
	"github.com/openai/openai-go/v3/shared"

	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/hostworker/clipolicy"
)

const deepSeekHost = "api.deepseek.com"

func (e *Executor) deepSeekService(key string, state *requestState) openai.ChatCompletionService {
	// The service constructor takes only explicit options and does not inherit OpenAI environment defaults.
	return openai.NewChatCompletionService(
		option.WithBaseURL("https://"+deepSeekHost),
		option.WithAPIKey(key),
		option.WithHTTPClient(e.client(deepSeekHost, "/chat/completions", state, maxResponseBytes)),
		option.WithMaxRetries(0),
	)
}

func (e *Executor) runDeepSeek(ctx context.Context, key, model string, turn ports.Turn, input []content, tools *toolSet, state *requestState, result *ports.TurnResult, usage *usageAccumulator) error {
	service := e.deepSeekService(key, state)
	request := openai.ChatCompletionNewParams{
		Model:           model,
		ReasoningEffort: deepSeekEffort(turn.Effort),
	}
	system := turn.SystemPrompt
	if len(turn.OutputSchema) != 0 {
		system += "\nReturn the final answer as a JSON object following this schema:\n" + string(turn.OutputSchema)
		request.ResponseFormat.OfJSONObject = &shared.ResponseFormatJSONObjectParam{}
	}
	if system != "" {
		request.Messages = append(request.Messages, openai.SystemMessage(system))
	}
	request.Messages = append(request.Messages, openai.UserMessage(deepSeekContent(input)))
	for _, def := range tools.definitions() {
		request.Tools = append(request.Tools, openai.ChatCompletionFunctionTool(shared.FunctionDefinitionParam{
			Name: def.name, Description: openai.String(def.description), Parameters: shared.FunctionParameters(def.schema),
		}))
	}
	options := []option.RequestOption{option.WithJSONSet("thinking.type", "enabled")}
	if len(tools.defs) == 0 && clipolicy.WebSearchAllowed(ctx) && e.SupportsPublicSearch(turn) {
		options = append(options, option.WithJSONSet("tools", []map[string]string{{"type": "deepseek_web_search"}}))
	}
	for round := 0; round <= maxToolRounds; round++ {
		request.MaxTokens = openai.Int(usage.remainingOutput())
		out, err := service.New(ctx, request, options...)
		if err != nil {
			return state.safeFailure()
		}
		if out == nil {
			return errResponse
		}
		recordDeepSeekUsage(usage, out)
		if len(out.Choices) != 1 {
			return errResponse
		}
		result.ReportedModel = out.Model
		choice := out.Choices[0]
		message := choice.Message
		if strings.TrimSpace(message.Content) != "" || len(message.ToolCalls) != 0 {
			state.output()
		}
		if len(message.ToolCalls) == 0 {
			if choice.FinishReason != "stop" || message.Role != "assistant" ||
				len(message.Content) > turn.ProcessOutputLimit() || !state.allowSilence && strings.TrimSpace(message.Content) == "" {
				return errResponse
			}
			result.RawText = message.Content
			return nil
		}
		if round == maxToolRounds || usage.remainingOutput() == 0 {
			return errBounds
		}
		if choice.FinishReason != "tool_calls" {
			return errResponse
		}
		calls := make([]toolCall, 0, len(message.ToolCalls))
		for _, call := range message.ToolCalls {
			if call.Type != "function" {
				return errTools
			}
			calls = append(calls, toolCall{id: call.ID, name: call.Function.Name, arguments: json.RawMessage(call.Function.Arguments)})
		}
		assistant, err := deepSeekAssistant(message)
		if err != nil {
			return err
		}
		outputs, err := tools.invoke(ctx, calls)
		if err != nil {
			return err
		}
		request.Messages = append(request.Messages, assistant)
		for i, response := range outputs {
			call := calls[i]
			request.Messages = append(request.Messages, param.Override[openai.ChatCompletionMessageParamUnion](map[string]any{
				"role": "tool", "tool_call_id": call.id, "content": deepSeekContent(response.parts),
			}))
		}
	}
	return errBounds
}

func deepSeekContent(parts []content) []openai.ChatCompletionContentPartUnionParam {
	out := make([]openai.ChatCompletionContentPartUnionParam, 0, len(parts))
	for _, p := range parts {
		if p.mime == "" {
			out = append(out, openai.TextContentPart(p.text))
		} else {
			out = append(out, openai.ImageContentPart(openai.ChatCompletionContentPartImageImageURLParam{
				URL: "data:" + p.mime + ";base64," + base64.StdEncoding.EncodeToString(p.data),
			}))
		}
	}
	return out
}

func deepSeekAssistant(message openai.ChatCompletionMessage) (openai.ChatCompletionMessageParamUnion, error) {
	var wire struct {
		Content   *string         `json:"content"`
		Reasoning *string         `json:"reasoning_content"`
		ToolCalls json.RawMessage `json:"tool_calls"`
	}
	if json.Unmarshal([]byte(message.RawJSON()), &wire) != nil || len(wire.ToolCalls) == 0 {
		return openai.ChatCompletionMessageParamUnion{}, errResponse
	}
	// Thinking mode requires reasoning_content on the assistant message when
	// replaying calls in this turn. It never leaves this request history.
	return param.Override[openai.ChatCompletionMessageParamUnion](map[string]any{
		"role": "assistant", "content": wire.Content,
		"reasoning_content": wire.Reasoning, "tool_calls": wire.ToolCalls,
	}), nil
}

func deepSeekEffort(effort string) shared.ReasoningEffort {
	switch effort {
	case "minimal", "low":
		return shared.ReasoningEffortLow
	case "max", "ultra":
		return shared.ReasoningEffortMax
	default:
		return shared.ReasoningEffortHigh
	}
}

func recordDeepSeekUsage(u *usageAccumulator, out *openai.ChatCompletion) bool {
	reported := out.Usage
	if !reported.JSON.PromptTokens.Valid() || !reported.JSON.CompletionTokens.Valid() {
		u.add(0, 0, 0, false)
		return false
	}
	var wire struct {
		Usage struct {
			CacheHit *int64 `json:"prompt_cache_hit_tokens"`
		} `json:"usage"`
	}
	_ = json.Unmarshal([]byte(out.RawJSON()), &wire)
	input := min(max(0, reported.PromptTokens), 4_000_000)
	cached := reported.PromptTokensDetails.CachedTokens
	if wire.Usage.CacheHit != nil {
		cached = *wire.Usage.CacheHit
	}
	u.add(input, min(max(0, cached), input), min(max(0, reported.CompletionTokens), 4_000_000), true)
	return true
}
