package speechengine

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/shanja-glinka/breans-speech/client"
)

// Client is the subscription API used by both local consumers.
type Client interface {
	Transcribe(context.Context, io.Reader, client.Request, func(client.Job)) (client.Job, error)
	Confirm(context.Context, string) error
}

// Recognizer uses an already connected service. ProgramHome is empty outside an installed personal release.
type Recognizer struct {
	Client      Client
	ProgramHome string
}

// Line is a segment timed in seconds from the beginning of its own recording.
type Line = client.Segment

func (r Recognizer) transcribe(ctx context.Context, data io.Reader, request client.Request, progress func(client.Job)) (*client.Transcript, error) {
	job, err := r.Client.Transcribe(ctx, data, request, progress)
	if job.ID != "" && (job.Transcript != nil || job.Error != nil) {
		// The result is now held by the consumer. Abandoned subscriptions expire at the service.
		clean, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
		_ = r.Client.Confirm(clean, job.ID)
		cancel()
	}
	if err != nil {
		return nil, Problem(err)
	}
	if job.Transcript == nil {
		return nil, Failure("service_unavailable")
	}
	if job.Transcript.Speech && strings.TrimSpace(job.Transcript.Text) != "" && r.ProgramHome != "" {
		removeLegacy(r.ProgramHome)
	}
	return job.Transcript, nil
}

// Only the obsolete ASR set is disposable. The browser, sign-in tools and voices are siblings.
func removeLegacy(program string) {
	root, err := os.OpenRoot(program)
	if err != nil {
		return
	}
	defer func() { _ = root.Close() }()
	for _, dir := range []string{"tools", "tools/meetings", "tools/meetings/2026.12.1"} {
		info, err := root.Lstat(dir)
		if err != nil || !info.IsDir() {
			return
		}
	}
	_ = root.RemoveAll("tools/meetings/2026.12.1")
}

// Dictation sends the interface language first, followed by English and Russian without duplicates.
func (r Recognizer) Dictation(ctx context.Context, recording []byte, language string) (string, error) {
	t, err := r.transcribe(ctx, bytes.NewReader(recording), client.Request{Use: "dictation", Languages: speechLanguages(language)}, nil)
	if err != nil {
		return "", err
	}
	if t.Truncated {
		return "", Failure("too_long")
	}
	return t.Text, nil
}

func speechLanguages(language string) []string {
	lang, _, _ := strings.Cut(strings.ToLower(strings.TrimSpace(language)), "-")
	lang, _, _ = strings.Cut(lang, "_")
	var languages []string
	for _, l := range []string{lang, "en", "ru"} {
		if len(l) >= 2 && len(l) <= 3 && strings.Trim(l, "abcdefghijklmnopqrstuvwxyz") == "" && !slices.Contains(languages, l) {
			languages = append(languages, l)
		}
	}
	return languages
}

// Voice recognises a bounded prefix. Progress is measured in seconds of processed sound.
func (r Recognizer) Voice(ctx context.Context, recording []byte, language string, seconds float64, progress func(float64)) (*client.Transcript, error) {
	req := client.Request{Use: "voice_message", MaxSeconds: seconds}
	if language != "" {
		req.Languages = speechLanguages(language)
	}
	return r.transcribe(ctx, bytes.NewReader(recording), req, func(job client.Job) {
		if progress != nil {
			progress(job.ProcessedSeconds)
		}
	})
}

// recording selects the batch queue through the service's use profile.
func (r Recognizer) recording(ctx context.Context, audio io.Reader) ([]Line, error) {
	t, err := r.transcribe(ctx, audio, client.Request{Use: "recording"}, nil)
	if err != nil {
		return nil, err
	}
	lines := t.Segments
	if len(lines) == 0 && t.Text != "" {
		lines = []Line{{End: t.ProcessedSeconds, Text: t.Text}}
	}
	if t.Truncated {
		return lines, fmt.Errorf("распознаны только первые %.1f с записи из-за ограничения длительности. Раздели запись и повтори", t.ProcessedSeconds)
	}
	return lines, nil
}

// Batch returns one result per completed input, including a successful prefix on failure.
// Separate jobs avoid guessing speaker boundaries
// when the service returns a single segment for several seconds of sound.
func (r Recognizer) Batch(ctx context.Context, utterances [][]int16) ([][]Line, error) {
	out := make([][]Line, len(utterances))
	for i, samples := range utterances {
		lines, err := r.recording(ctx, bytes.NewReader(wav(samples)))
		if err != nil {
			return out[:i], err
		}
		out[i] = lines
	}
	return out, nil
}

// TranscribeFile streams only the approved regular file. The decoder receives no path.
func (r Recognizer) TranscribeFile(ctx context.Context, input string) ([]Line, error) {
	f, err := os.OpenFile(input, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0) //nolint:gosec // the caller authorised the recording
	if err != nil {
		return nil, Failure("file_not_found")
	}
	defer func() { _ = f.Close() }()
	if info, err := f.Stat(); err != nil || !info.Mode().IsRegular() {
		return nil, Failure("audio_unreadable")
	}
	return r.recording(ctx, f)
}
