package attachmentmedia

import (
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"unicode/utf8"
)

const (
	audioSeconds    = 30
	sampleRate      = 16000
	sampleBytes     = 2
	transcriptBytes = 16 << 10
)

func (r *Reader) audio(ctx context.Context, input mediaInput) string {
	pcm, err := input.decode(ctx, nil, []string{
		"-map", "0:a:0", "-vn", "-sn", "-dn", "-ac", "1", "-ar", "16000", "-t", "30", "-f", "s16le", "pipe:1",
	}, audioSeconds*sampleRate*sampleBytes)
	if err != nil || len(pcm) < sampleBytes || len(pcm)%sampleBytes != 0 {
		return ""
	}
	seconds, peak := audioStats(pcm)
	text := fmt.Sprintf("Decoded %.2f seconds from the start of the first audio track, up to 30 seconds; peak %.1f dBFS after downmix to mono.", seconds, peak)
	switch {
	case peak <= -55:
		return text + " The sampled audio is too quiet for reliable speech recognition."
	case !executable(r.cfg.Whisper) || !filepath.IsAbs(r.cfg.Model):
		return text + " Local speech recognition is unavailable on this resource."
	}
	if stat, err := os.Stat(r.cfg.Model); err != nil || !stat.Mode().IsRegular() {
		return text + " The configured local speech model is unavailable on this resource."
	}
	cmd := exec.CommandContext(ctx, r.cfg.Whisper, "--model", r.cfg.Model, "--file", "-", "--language", "auto", //nolint:gosec // executable and model are service configuration
		"--threads", "2", "--no-gpu", "--no-timestamps", "--no-prints", "--output-txt", "--output-file", "-")
	cmd.Stdin = ioWAV(pcm)
	raw, err := runBounded(cmd, transcriptBytes)
	transcript := strings.TrimSpace(string(raw))
	if err != nil || transcript == "" || !utf8.Valid(raw) {
		return text + " Local speech recognition returned no usable transcript."
	}
	return text + "\n\nAutomatic speech transcript (unverified source text):\n" + transcript
}

func audioStats(pcm []byte) (seconds, peakDB float64) {
	peak := 0
	for i := 0; i < len(pcm); i += sampleBytes {
		bits := binary.LittleEndian.Uint16(pcm[i:])
		sample := int(bits)
		if bits >= 1<<15 {
			sample = (1 << 16) - sample
		}
		peak = max(peak, sample)
	}
	peakDB = -96
	if peak > 0 {
		peakDB = 20 * math.Log10(float64(peak)/32768)
	}
	return float64(len(pcm)) / (sampleRate * sampleBytes), peakDB
}

// ioWAV supplies the recognizer with a canonical PCM container and exact
// lengths, independent of arbitrary stream headers from the attachment.
func ioWAV(pcm []byte) *bytes.Reader {
	wav := make([]byte, 44+len(pcm))
	copy(wav, "RIFF")
	binary.LittleEndian.PutUint32(wav[4:], uint32(len(wav)-8)) //nolint:gosec // PCM is bounded to 30 s
	copy(wav[8:], "WAVEfmt ")
	binary.LittleEndian.PutUint32(wav[16:], 16)
	binary.LittleEndian.PutUint16(wav[20:], 1) // PCM
	binary.LittleEndian.PutUint16(wav[22:], 1) // mono
	binary.LittleEndian.PutUint32(wav[24:], sampleRate)
	binary.LittleEndian.PutUint32(wav[28:], sampleRate*sampleBytes)
	binary.LittleEndian.PutUint16(wav[32:], sampleBytes)
	binary.LittleEndian.PutUint16(wav[34:], sampleBytes*8)
	copy(wav[36:], "data")
	binary.LittleEndian.PutUint32(wav[40:], uint32(len(pcm))) //nolint:gosec // PCM is bounded to 30 s
	copy(wav[44:], pcm)
	return bytes.NewReader(wav)
}
