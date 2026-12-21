package config

// AttachmentMediaConfig names deployment-controlled local media tools. The
// tools run with an empty environment and accept no model-supplied paths.
type AttachmentMediaConfig struct {
	// FFmpeg is the absolute path of a local FFmpeg with fd protocol support.
	FFmpeg string `env:"ATTACHMENT_FFMPEG"`
	// Whisper is the absolute path of a local whisper.cpp CLI with stdin and stdout support.
	Whisper string `env:"ATTACHMENT_WHISPER"`
	// WhisperModel is an absolute path of a local whisper.cpp speech model.
	WhisperModel string `env:"ATTACHMENT_WHISPER_MODEL"`
}
