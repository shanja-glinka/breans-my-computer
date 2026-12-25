package workparticipantmcp

import (
	"encoding/json"
	"sync"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workskillv1"
)

const (
	maxToolResponseBytes      = workskillv1.MaxCallArgsBytes*4 + 16<<10
	maxReturnedToolBytes      = 8 << 20
	maxImageToolResponseBytes = 8 << 20
	maxReturnedImageToolBytes = 8 << 20
)

type invocationBudget struct {
	mu             sync.Mutex
	calls          int
	returned       int
	returnedImages int
	reserved       int
}

func (b *invocationBudget) Begin() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.calls >= workskillv1.MaxCallsPerAttempt || maxReturnedToolBytes-b.returned-b.reserved < maxToolResponseBytes {
		return false
	}
	b.calls++
	b.reserved += maxToolResponseBytes
	return true
}

func (b *invocationBudget) Finish(result *mcp.CallToolResult) *mcp.CallToolResult {
	if result == nil {
		result = errorResult("invalid_response", "the Work skill returned no result")
	}
	encoded, _ := json.Marshal(result.Content)
	isImage := hasImage(result.Content)
	responseLimit := maxToolResponseBytes
	if isImage {
		responseLimit = maxImageToolResponseBytes
	}
	tooLarge := len(encoded) > responseLimit
	b.mu.Lock()
	reservation := min(b.reserved, maxToolResponseBytes)
	reservedOthers := b.reserved - reservation
	if isImage {
		tooLarge = tooLarge || b.returnedImages+len(encoded) > maxReturnedImageToolBytes
	} else {
		tooLarge = tooLarge || b.returned+len(encoded)+reservedOthers > maxReturnedToolBytes
	}
	if tooLarge {
		var original orchestration.WorkParticipantResponse
		if len(result.Content) > 0 {
			if content, ok := result.Content[0].(*mcp.TextContent); ok {
				_ = json.Unmarshal([]byte(content.Text), &original)
			}
		}
		recovery := []string{"Call work_receipt with a new request_id and the original_request_id from this call."}
		if original.RequestID == "" {
			recovery = []string{"Do not repeat a tool that changes state until you have checked its effect another way."}
		}
		result = responseResult(orchestration.WorkParticipantResponse{
			RequestID: original.RequestID,
			Status:    string(workskillv1.StatusUnknown), Effect: string(workskillv1.EffectUnknown), Code: "participant_response_too_large",
			Message:  "The Work core response exceeded the native tool response bound; the effect may have occurred.",
			Recovery: recovery,
		})
		encoded, _ = json.Marshal(result.Content)
	}
	b.reserved -= reservation
	if isImage && !tooLarge {
		b.returnedImages += len(encoded)
	} else {
		b.returned += len(encoded)
	}
	b.mu.Unlock()
	return result
}

func hasImage(content []mcp.Content) bool {
	for _, block := range content {
		if _, ok := block.(*mcp.ImageContent); ok {
			return true
		}
	}
	return false
}

func budgetRefusal() *mcp.CallToolResult {
	return responseResult(orchestration.WorkParticipantResponse{
		Status: string(workskillv1.StatusRefused), Effect: string(workskillv1.EffectNone), Code: "transport_budget_exhausted",
		Message:  "This attempt reached its bounded Work skill call or response budget; no further Work operation was made.",
		Recovery: []string{"Stop calling Work skills for this attempt and report the limit plainly."},
	})
}
