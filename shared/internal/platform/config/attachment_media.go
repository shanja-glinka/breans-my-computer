package config

// AttachmentMediaConfig names deployment-controlled local media tools. The
// tools run with an empty environment and accept no model-supplied paths.
type AttachmentMediaConfig struct {
	// FFmpeg is the absolute path of a local FFmpeg with fd protocol support.
	FFmpeg string `env:"ATTACHMENT_FFMPEG"`
}
