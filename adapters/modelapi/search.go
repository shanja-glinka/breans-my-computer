package modelapi

import (
	"context"
	"encoding/json"
	"net/url"
	"strings"
	"unicode"

	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"

	"github.com/openai/openai-go/v3"
	"github.com/openai/openai-go/v3/option"
)

const (
	publicSearchName         = "public_web_search"
	publicSearchQueryBytes   = 512
	publicSearchOutputTokens = 512
)

func (e *Executor) publicSearchTool(key string, usage *usageAccumulator, remaining int, events chan<- ports.TurnEvent) toolDefinition {
	description := "Search the public web once with a short public query. Omit private names, data, and conversation content."
	if remaining > 1 {
		description = "Search the public web up to four times with short public queries. Omit private names, data, and conversation content."
	}
	return toolDefinition{
		name:        publicSearchName,
		description: description,
		schema: map[string]any{
			"type": "object", "additionalProperties": false, "required": []string{"query"},
			"properties": map[string]any{"query": map[string]any{"type": "string", "maxLength": publicSearchQueryBytes}},
		},
		dynamic: func(ctx context.Context, call toolCall) (toolResult, error) {
			var args map[string]string
			if json.Unmarshal(call.arguments, &args) != nil || len(args) != 1 {
				return searchRefusal("Give one short public search query."), nil
			}
			query := strings.TrimSpace(args["query"])
			if query == "" || len(query) > publicSearchQueryBytes || strings.ContainsFunc(query, unicode.IsControl) {
				return searchRefusal("Give one short public search query."), nil
			}
			if remaining <= 0 || !usage.value.Complete || usage.remainingOutput() <= publicSearchOutputTokens {
				return searchRefusal("The public search allowance of this turn is unavailable."), nil
			}
			if err := ctx.Err(); err != nil {
				return toolResult{}, err
			}
			remaining--
			if events != nil {
				select {
				case events <- ports.TurnEvent{Type: "web_search"}:
				case <-ctx.Done():
					return toolResult{}, ctx.Err()
				}
			}
			return e.deepSeekPublicSearch(ctx, key, query, usage), nil
		},
	}
}

func (e *Executor) deepSeekPublicSearch(ctx context.Context, key, query string, usage *usageAccumulator) toolResult {
	state := &requestState{}
	service := e.deepSeekService(key, state)
	out, err := service.New(ctx, openai.ChatCompletionNewParams{
		Model: "deepseek-flash", MaxTokens: openai.Int(publicSearchOutputTokens),
		Messages: []openai.ChatCompletionMessageParamUnion{
			openai.SystemMessage("Search the public web for the query and return a short factual summary with sources."),
			openai.UserMessage(query),
		},
	}, option.WithJSONSet("thinking.type", "disabled"), option.WithJSONSet("tools", []map[string]string{{"type": "deepseek_web_search"}}))
	if err != nil || out == nil {
		if state.started {
			usage.unreportedOutput += publicSearchOutputTokens
			usage.value.Complete = false
		}
		return searchRefusal("The public search request failed.")
	}
	if !recordDeepSeekUsage(usage, out) {
		usage.unreportedOutput += publicSearchOutputTokens
	}
	if len(out.Choices) != 1 || out.Choices[0].FinishReason != "stop" {
		return searchRefusal("The public search did not return a usable result.")
	}
	answer := publicSearchResult(out.Choices[0].Message)
	if answer == "" {
		return searchRefusal("The public search did not return a usable result.")
	}
	return toolResult{parts: []content{{text: answer}}}
}

func publicSearchResult(message openai.ChatCompletionMessage) string {
	if message.Role != "assistant" || strings.TrimSpace(message.Content) == "" || len(message.Content) > 16<<10 {
		return ""
	}
	var wire struct {
		Calls []struct {
			Calls []struct {
				Type   string `json:"type"`
				Status string `json:"status"`
			} `json:"calls"`
		} `json:"server_tool_calls"`
		Annotations []struct {
			Citation struct {
				URL string `json:"url"`
			} `json:"url_citation"`
		} `json:"annotations"`
	}
	if json.Unmarshal([]byte(message.RawJSON()), &wire) != nil {
		return ""
	}
	searched := false
	for _, step := range wire.Calls {
		for _, call := range step.Calls {
			searched = searched || call.Type == "deepseek_web_search" && call.Status == "completed"
		}
	}
	if !searched {
		return ""
	}
	sources := make(map[string]bool)
	var answer strings.Builder
	answer.WriteString(message.Content)
	for _, citation := range wire.Annotations {
		src := citation.Citation.URL
		link, err := url.Parse(src)
		if err != nil || len(src) > 1024 || link.Scheme != "https" || link.Hostname() == "" || link.User != nil || sources[src] {
			continue
		}
		sources[src] = true
		answer.WriteString("\nSource: ")
		answer.WriteString(src)
		if len(sources) == 6 {
			break
		}
	}
	return answer.String()
}

func searchRefusal(text string) toolResult {
	return toolResult{parts: []content{{text: text}}, failed: true}
}
