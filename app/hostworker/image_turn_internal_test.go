package hostworker

import (
	"strings"
	"testing"

	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
)

// E1: an image a Work tool returns to an attempt decided to be a text turn (the core or the file store changed after the decision) never reaches the
// CLI: the answer keeps its text and says the image is not shown. An image turn keeps it.
func TestATextTurnDropsTheImageOfAWorkTool(t *testing.T) {
	t.Parallel()
	resp := ports.WorkParticipantResponse{Status: "applied", Message: "captured", Image: &ports.WorkParticipantImage{MIME: "image/png", Data: []byte{0x89, 'P', 'N', 'G'}}}
	if got := withoutUnadmittedImage(resp, true); got.Image == nil || got.Message != "captured" {
		t.Fatalf("an image turn lost its image: %+v", got)
	}
	got := withoutUnadmittedImage(resp, false)
	if got.Image != nil || !strings.HasPrefix(got.Message, "captured ") || !strings.Contains(got.Message, imageNotAdmitted) || got.Status != "applied" {
		t.Fatalf("a text turn kept the image or lost the text: %+v", got)
	}
	if text := (ports.WorkParticipantResponse{Message: "ok"}); withoutUnadmittedImage(text, false).Message != "ok" {
		t.Fatal("an answer without an image changed")
	}
}
