package speechengine

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// MaxDictationSeconds bounds one dictated recording (D-225).
const MaxDictationSeconds = 5 * 60

// ErrRecording reports a recording this package does not read: not 16-bit mono PCM, cut short, or too long.
var ErrRecording = errors.New("speechengine: the recording is not readable speech")

// TranscribeDictation turns one short recording, 16-bit mono PCM in a WAV container, into one text. Silence is an empty text. The
// sound is on the disk only while it is recognised, in a private directory under workDir.
func TranscribeDictation(ctx context.Context, tools Toolset, recording []byte, language, workDir string) (string, error) {
	samples, err := dictated(recording)
	if err != nil {
		return "", err
	}
	program, err := tools.Recognizer()
	if err != nil {
		return "", err
	}
	scratch, err := os.MkdirTemp(workDir, "breans-dictation-")
	if err != nil {
		return "", err
	}
	defer func() { _ = os.RemoveAll(scratch) }()
	wav := filepath.Join(scratch, "sound.wav")
	if err := WriteWAV(wav, louder(samples)); err != nil {
		return "", err
	}
	var lang Language
	lang.Set(language)
	lines, err := Recognizer{Tools: tools, Program: program, Scratch: scratch}.recognize(ctx, &lang, wav)
	if err != nil {
		return "", err
	}
	parts := make([]string, 0, len(lines))
	for _, l := range lines {
		parts = append(parts, l.Text)
	}
	return strings.Join(parts, " "), nil
}

// dictated reads the samples of a recording of an app and brings them to [SampleRate]. The recording comes from a person's
// device: every size of it is checked against the bytes that are there.
func dictated(b []byte) ([]int16, error) {
	if len(b) < 12 || string(b[:4]) != "RIFF" || string(b[8:12]) != "WAVE" {
		return nil, ErrRecording
	}
	rate := 0
	for at := 12; at+8 <= len(b); {
		size := int(binary.LittleEndian.Uint32(b[at+4:]))
		body := b[at+8:]
		switch string(b[at : at+4]) {
		case "fmt ":
			if size < 16 || len(body) < 16 {
				return nil, ErrRecording
			}
			format, channels, bits := binary.LittleEndian.Uint16(body), binary.LittleEndian.Uint16(body[2:]), binary.LittleEndian.Uint16(body[14:])
			rate = int(binary.LittleEndian.Uint32(body[4:]))
			if format != 1 || channels != 1 || bits != 16 || rate < 8000 || rate > 48000 {
				return nil, fmt.Errorf("%w: format %d, %d channels, %d bits, %d Hz", ErrRecording, format, channels, bits, rate)
			}
		case "data":
			if rate == 0 {
				return nil, ErrRecording
			}
			samples := DecodePCM(body[:min(size, len(body))])
			if len(samples) > (MaxDictationSeconds+5)*rate {
				return nil, fmt.Errorf("%w: longer than %d seconds", ErrRecording, MaxDictationSeconds)
			}
			return resample(samples, rate), nil
		}
		if size > len(body) {
			return nil, ErrRecording
		}
		at += 8 + size + size%2
	}
	return nil, ErrRecording
}

// resample brings samples of rate to [SampleRate], averaging where the rate goes down.
func resample(s []int16, rate int) []int16 {
	if rate == SampleRate || len(s) == 0 {
		return s
	}
	out := make([]int16, len(s)*SampleRate/rate)
	for i := range out {
		from := i * rate / SampleRate
		to := min(max((i+1)*rate/SampleRate, from+1), len(s))
		sum := 0
		for _, v := range s[from:to] {
			sum += int(v)
		}
		out[i] = int16(sum / (to - from)) //nolint:gosec // the mean of 16-bit samples
	}
	return out
}
