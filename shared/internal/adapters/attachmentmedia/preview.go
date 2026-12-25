package attachmentmedia

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/attachment"
	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/media"
)

const (
	maxParallel = 2
	readTimeout = 20 * time.Second
)

// Config names local executables and a speech model from trusted deployment configuration.
// FindFFmpeg may supply a checked installation when FFmpeg is empty.
type Config struct {
	FFmpeg     string
	FindFFmpeg func() string
	Whisper    string
	Model      string
}

// Reader owns the shared limit on simultaneous selected media reads in one process.
type Reader struct {
	cfg  Config
	busy chan struct{}
}

// New creates a local media reader. Blank tool paths leave the corresponding capabilities unavailable.
func New(c Config) *Reader {
	return &Reader{cfg: c, busy: make(chan struct{}, maxParallel)}
}

// ReadAV processes only the supplied bytes with a forced demuxer and bounded output.
// No file name, path, model flag, or URL supplied by the user reaches a child.
func (r *Reader) ReadAV(ctx context.Context, source io.Reader, mime string, size, imageBudget, textBudget int64) attachment.AVPreview {
	format := demuxer(mime)
	if format == "" || size < 1 || size > attachment.MaxDocumentSourceBytes || (imageBudget < 1 && textBudget < 1) {
		return unsupported("audio or video is outside the supported format and size limits")
	}
	select {
	case r.busy <- struct{}{}:
		defer func() { <-r.busy }()
	default:
		return unsupported("the attachment reader is busy; try again later")
	}
	ffmpeg := r.cfg.FFmpeg
	if ffmpeg == "" && r.cfg.FindFFmpeg != nil {
		ffmpeg = r.cfg.FindFFmpeg()
	}
	if !executable(ffmpeg) {
		return unsupported("the local audio/video decoder is unavailable on this resource")
	}
	ctx, cancel := context.WithTimeout(ctx, readTimeout)
	defer cancel()
	file, err := sourceFile(source, size)
	if err != nil {
		return attachment.AVPreview{Status: attachment.StatusUnreadable, Reason: "the stored media bytes could not be read"}
	}
	defer file.Close() //nolint:errcheck // source is anonymous and read-only from here

	input := mediaInput{program: ffmpeg, file: file, format: format}
	out := attachment.AVPreview{Status: attachment.StatusPartial}
	var notes []string
	if attachment.IsVideo(mime) {
		if imageBudget > 0 {
			preview, note := input.video(ctx, imageBudget)
			out.JPEG = preview
			notes = append(notes, note)
		} else {
			notes = append(notes, "this read only returns text; video frames were not viewed")
		}
	}
	if textBudget > 0 {
		out.Text = r.audio(ctx, input)
		if out.Text == "" {
			notes = append(notes, "no audio samples were decoded from the first audio track")
		} else {
			notes = append(notes, "audio description covers at most the first 30 seconds of the first track")
		}
		if int64(len(out.Text)) > textBudget {
			for textBudget > 0 && !utf8.RuneStart(out.Text[textBudget]) {
				textBudget--
			}
			out.Text = out.Text[:textBudget]
			notes = append(notes, "audio description shortened to the remaining text budget")
		}
	} else if len(out.JPEG) != 0 {
		notes = append(notes, "sound was not read; select the text representation for an audio description")
	}
	if ctx.Err() != nil && len(out.JPEG) == 0 && out.Text == "" {
		return attachment.AVPreview{Status: attachment.StatusUnreadable, Reason: "the media read timed out or was cancelled"}
	}
	if len(out.JPEG) == 0 && out.Text == "" {
		notes = append(notes, "no decodable content fit this read")
		out.Status = attachment.StatusUnreadable
	}
	out.Reason = strings.Join(notes, ". ")
	return out
}

func unsupported(reason string) attachment.AVPreview {
	return attachment.AVPreview{Status: attachment.StatusUnsupported, Reason: reason}
}

func executable(path string) bool {
	if !filepath.IsAbs(path) {
		return false
	}
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular() && info.Mode().Perm()&0o111 != 0
}

func demuxer(mime string) string {
	switch mime {
	case media.MIMEMP3:
		return "mp3"
	case media.MIMEWAV:
		return "wav"
	case media.MIMEOgg:
		return "ogg"
	case media.MIMEFLAC:
		return "flac"
	case media.MIMEM4A, media.MIMEMP4, media.MIMEQuickTime:
		return "mov"
	case media.MIMEWebM:
		return "matroska"
	default:
		return ""
	}
}

// sourceFile makes a bounded seekable input for formats (notably MP4) that can
// store their indices after the media data. The staging file is unlinked before
// any source bytes are written, including on an error path.
func sourceFile(source io.Reader, size int64) (*os.File, error) {
	f, err := os.CreateTemp("", "breans-attachment-")
	if err != nil {
		return nil, err
	}
	if err := os.Remove(f.Name()); err != nil {
		_ = f.Close()
		return nil, err
	}
	n, err := io.Copy(f, io.LimitReader(source, size+1))
	if err != nil || n != size {
		_ = f.Close()
		return nil, fmt.Errorf("stored source has the wrong length: got %d bytes, want %d", n, size)
	}
	return f, nil
}

type mediaInput struct {
	program string
	file    *os.File
	format  string
}

func (m mediaInput) decode(ctx context.Context, before, output []string, limit int64) ([]byte, error) {
	if _, err := m.file.Seek(0, io.SeekStart); err != nil {
		return nil, err
	}
	args := []string{
		"-hide_banner", "-nostdin", "-loglevel", "error", "-max_alloc", "67108864", "-filter_threads", "1",
		"-protocol_whitelist", "fd", "-f", m.format, "-threads", "1", "-max_pixels", "30000000", "-probesize", "2097152", "-analyzeduration", "3000000",
	}
	if m.format == "mov" {
		args = append(args, "-enable_drefs", "0")
	}
	args = append(args, before...)
	args = append(args, "-fd", "3", "-i", "fd:")
	args = append(args, output...)
	cmd := exec.CommandContext(ctx, m.program, args...) //nolint:gosec // executable is configured by the service operator; arguments are fixed
	cmd.ExtraFiles = []*os.File{m.file}
	return runBounded(cmd, limit)
}

// runBounded discards diagnostics because source metadata may appear in stderr.
// Returning an error from Write closes the pipe when an output exceeds its bound.
func runBounded(cmd *exec.Cmd, limit int64) ([]byte, error) {
	out := &limitedOutput{remaining: limit}
	cmd.Env = []string{}
	cmd.Stdout = out
	cmd.WaitDelay = time.Second
	if err := cmd.Run(); err != nil {
		return nil, err
	}
	return out.buffer.Bytes(), nil
}

type limitedOutput struct {
	buffer    bytes.Buffer
	remaining int64
}

func (w *limitedOutput) Write(p []byte) (int, error) {
	if int64(len(p)) > w.remaining {
		return 0, errors.New("attachment extraction exceeded its output bound")
	}
	w.remaining -= int64(len(p))
	return w.buffer.Write(p)
}
