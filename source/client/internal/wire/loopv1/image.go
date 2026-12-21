package loopv1

import (
	"strings"
	"unicode/utf8"
)

// ToolGenerateImage queues one generated image in the current conversation.
const ToolGenerateImage = "generate_image"

// ToolPublishGeneratedImage is a host-only final action carrying a generation from this turn.
const ToolPublishGeneratedImage = "publish_generated_image"

// UndeliveredImageUnavailable means native generation was unavailable before inference.
const UndeliveredImageUnavailable = "image_generation_unavailable"

// MaxImagePromptBytes bounds one explicit image prompt.
const MaxImagePromptBytes = 4096

// PublishGeneratedImageArgs is the JPEG returned by the provider for the one confirmed input.
type PublishGeneratedImageArgs struct {
	JPEG []byte `json:"jpeg"`
}

// ActionArgumentsLimit allows an encoded image only on the host's final action for an image turn.
func (a ActRequest) ActionArgumentsLimit() int {
	if a.IsGeneratedImageFinal() {
		return 3 << 20
	}
	return MaxArgumentsBytes
}

// IsGeneratedImageFinal reports whether the action has the host-only envelope for a generation result.
func (a ActRequest) IsGeneratedImageFinal() bool {
	if a.Tool != ToolPublishGeneratedImage || !a.HostFinal || len(a.CommandIDs) != 1 {
		return false
	}
	thread, rest, ok := strings.Cut(a.ActionKey, ":")
	turn, call, valid := strings.Cut(rest, ":")
	return ok && valid && thread != "" && turn != "" && call == "generated-image"
}

func (in Input) imageValid(m Manifest) bool {
	if !m.GenerateImages {
		return in.ImagePrompt == ""
	}
	return in.Kind == KindMessage && in.SourceMessageID != "" && in.SourceRevision > 0 &&
		in.ImagePrompt != "" && len(in.ImagePrompt) <= MaxImagePromptBytes && utf8.ValidString(in.ImagePrompt) &&
		(m.Executor == "codex" || m.Executor == "gemini") && GenerationToolProfile(m.ToolProfile) && in.SteerTurnID == "" && in.Initiative == nil
}

// GenerationToolProfile reports whether a conversation profile can advertise image generation.
func GenerationToolProfile(profile string) bool {
	switch profile {
	case ToolProfileText, ToolProfileComputer, ToolProfileGroupText:
		return true
	default:
		return false
	}
}
