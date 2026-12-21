package videoengine

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"unicode/utf8"
)

// Line is one phrase of a narration.
type Line struct {
	Text  string  `json:"text"`
	At    float64 `json:"at,omitempty"`    // start in seconds; zero follows the line before after Pause
	Pause float64 `json:"pause,omitempty"` // silence before the line when At is not set (default 0.35 s)
	Voice string  `json:"voice,omitempty"` // a voice of the toolset; empty is the voice of the narration
	Speed float64 `json:"speed,omitempty"` // 0.6..1.6, 1 is the natural pace of the voice
}

// Spoken is where a line ended up.
type Spoken struct {
	Line
	Start, End float64
	Words      int
}

// Narration limits.
const (
	MaxLines     = 200
	MaxLineRunes = 600
	voicePause   = 0.35
)

// FindVoice returns the voice of id, or the first voice of the language when id is a language ("ru", "en").
func FindVoice(id string) (Voice, bool) {
	for _, v := range Voices() {
		if v.ID == id {
			return v, true
		}
	}
	for _, v := range Voices() {
		if v.Language == id {
			return v, true
		}
	}
	return Voice{}, false
}

// Speak synthesises the lines with voice (the default for lines that name none) into one 48 kHz mono 16-bit WAV at out and
// returns where each line is. tmp is a private directory for the parts.
func (t Toolset) Speak(ctx context.Context, lines []Line, voice, tmp, out string) ([]Spoken, error) {
	if len(lines) == 0 || len(lines) > MaxLines {
		return nil, fmt.Errorf("a narration has 1..%d lines", MaxLines)
	}
	program, err := t.Speech()
	if err != nil {
		return nil, err
	}
	var spoken []Spoken
	var track []float32
	const rate = 48000
	cursor := 0.0
	for i, l := range lines {
		text := strings.Join(strings.Fields(l.Text), " ")
		if text == "" {
			return nil, fmt.Errorf("line %d is empty", i+1)
		}
		if utf8.RuneCountInString(text) > MaxLineRunes {
			return nil, fmt.Errorf("line %d is longer than %d characters: split it", i+1, MaxLineRunes)
		}
		id := l.Voice
		if id == "" {
			id = voice
		}
		v, ok := FindVoice(id)
		if !ok {
			return nil, fmt.Errorf("line %d: no voice %q (voices: %s)", i+1, id, voiceIDs())
		}
		speed := l.Speed
		if speed == 0 {
			speed = 1
		}
		if speed < 0.6 || speed > 1.6 {
			return nil, fmt.Errorf("line %d: speed %v is outside 0.6..1.6", i+1, speed)
		}
		part := filepath.Join(tmp, fmt.Sprintf("line-%03d.wav", i+1))
		cmd := exec.CommandContext(ctx, program, //nolint:gosec // program is the voice executable of the toolset checked by its sha256; the text is one argument
			"--vits-model="+t.Path(v.Model), "--vits-tokens="+t.Path(v.Tokens), "--vits-data-dir="+t.Path(v.Data),
			"--vits-length-scale="+strconv.FormatFloat(1/speed, 'f', 3, 64), "--num-threads=2", "--debug=0",
			"--output-filename="+part, text)
		cmd.Env = []string{}
		cmd.Dir = tmp
		if b, err := cmd.CombinedOutput(); err != nil {
			return nil, fmt.Errorf("line %d: the voice failed: %w: %s", i+1, err, tailText(string(b)))
		}
		samples, srcRate, err := readWAV(part)
		if err != nil {
			return nil, fmt.Errorf("line %d: %w", i+1, err)
		}
		samples = resample(trimSilence(samples, srcRate), srcRate, rate)
		start := l.At
		if start == 0 {
			pause := l.Pause
			if pause == 0 && i > 0 {
				pause = voicePause
			}
			start = cursor + pause
		}
		if start < cursor-0.05 && i > 0 {
			return nil, fmt.Errorf("line %d starts at %.2f s, before line %d ends at %.2f s: move it or shorten the text", i+1, start, i, cursor)
		}
		end := start + float64(len(samples))/rate
		need := int(math.Ceil(end * rate))
		if need > len(track) {
			track = append(track, make([]float32, need-len(track))...)
		}
		off := int(math.Round(start * rate))
		for k, s := range samples {
			if off+k < len(track) {
				track[off+k] += s
			}
		}
		cursor = end
		spoken = append(spoken, Spoken{Text: text, At: l.At, Pause: l.Pause, Voice: v.ID, Speed: speed, Start: start, End: end, Words: len(strings.Fields(text))})
	}
	track = append(track, make([]float32, rate/4)...)
	return spoken, writeWAV(out, track, rate)
}

func voiceIDs() string {
	var ids []string
	for _, v := range Voices() {
		ids = append(ids, v.ID)
	}
	return strings.Join(ids, ", ")
}

// readWAV reads a 16-bit PCM WAV (mono or the first channel) as samples in -1..1.
func readWAV(p string) (samples []float32, sampleRate int, err error) {
	f, err := os.Open(p) //nolint:gosec // p is the part the voice program wrote into the private scratch directory
	if err != nil {
		return nil, 0, err
	}
	defer func() { _ = f.Close() }()
	var hdr [12]byte
	if _, err := io.ReadFull(f, hdr[:]); err != nil || string(hdr[0:4]) != "RIFF" || string(hdr[8:12]) != "WAVE" {
		return nil, 0, errors.New("the voice wrote no WAV file")
	}
	var channels, bits uint16
	var rate uint32
	for {
		var ch [8]byte
		if _, err := io.ReadFull(f, ch[:]); err != nil {
			return nil, 0, errors.New("the WAV file has no data")
		}
		size := binary.LittleEndian.Uint32(ch[4:])
		switch string(ch[0:4]) {
		case "fmt ":
			b := make([]byte, size)
			if _, err := io.ReadFull(f, b); err != nil || size < 16 {
				return nil, 0, errors.New("the WAV format is broken")
			}
			if binary.LittleEndian.Uint16(b[0:]) != 1 {
				return nil, 0, errors.New("the WAV file is not PCM")
			}
			channels, rate, bits = binary.LittleEndian.Uint16(b[2:]), binary.LittleEndian.Uint32(b[4:]), binary.LittleEndian.Uint16(b[14:])
		case "data":
			if bits != 16 || channels == 0 || rate == 0 {
				return nil, 0, errors.New("the WAV file is not 16-bit PCM")
			}
			b := make([]byte, size)
			n, _ := io.ReadFull(f, b)
			b = b[:n]
			frame := int(channels) * 2
			out := make([]float32, len(b)/frame)
			for i := range out {
				out[i] = float32(int16(binary.LittleEndian.Uint16(b[i*frame:]))) / 32768 //nolint:gosec // the bits of a signed 16-bit sample
			}
			return out, int(rate), nil
		default:
			if _, err := f.Seek(int64(size+size%2), io.SeekCurrent); err != nil {
				return nil, 0, err
			}
		}
	}
}

// trimSilence cuts the near-silent start and end the voice leaves, keeping 30 ms.
func trimSilence(s []float32, rate int) []float32 {
	const th = 0.006
	a, b := 0, len(s)
	for a < b && math.Abs(float64(s[a])) < th {
		a++
	}
	for b > a && math.Abs(float64(s[b-1])) < th {
		b--
	}
	pad := rate * 3 / 100
	return s[max(0, a-pad):min(len(s), b+pad)]
}

// resample changes the rate by linear interpolation (speech only: the voices are 22.05 kHz).
func resample(s []float32, from, to int) []float32 {
	if from == to || len(s) == 0 {
		return s
	}
	n := int(int64(len(s)) * int64(to) / int64(from))
	out := make([]float32, n)
	step := float64(from) / float64(to)
	for i := range out {
		x := float64(i) * step
		k := int(x)
		fr := float32(x - float64(k))
		a := s[min(k, len(s)-1)]
		b := s[min(k+1, len(s)-1)]
		out[i] = a + (b-a)*fr
	}
	return out
}

// writeWAV writes mono 16-bit PCM, clipping to -1..1.
func writeWAV(p string, s []float32, rate int) error {
	f, err := os.OpenFile(p, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600) //nolint:gosec // p is a new file in the private scratch directory of the command
	if err != nil {
		return err
	}
	data := make([]byte, 44+2*len(s))
	copy(data[0:], "RIFF")
	binary.LittleEndian.PutUint32(data[4:], uint32(36+2*len(s))) //nolint:gosec // a voice track is at most 600 s at 48 kHz
	copy(data[8:], "WAVEfmt ")
	binary.LittleEndian.PutUint32(data[16:], 16)
	binary.LittleEndian.PutUint16(data[20:], 1)
	binary.LittleEndian.PutUint16(data[22:], 1)
	binary.LittleEndian.PutUint32(data[24:], uint32(rate))   //nolint:gosec // 48000
	binary.LittleEndian.PutUint32(data[28:], uint32(rate*2)) //nolint:gosec // 96000
	binary.LittleEndian.PutUint16(data[32:], 2)
	binary.LittleEndian.PutUint16(data[34:], 16)
	copy(data[36:], "data")
	binary.LittleEndian.PutUint32(data[40:], uint32(2*len(s))) //nolint:gosec // a voice track is at most 600 s at 48 kHz
	for i, v := range s {
		v = max(-1, min(1, v))
		binary.LittleEndian.PutUint16(data[44+2*i:], uint16(int16(math.Round(float64(v)*32767)))) //nolint:gosec // the bits of a signed 16-bit sample
	}
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		return err
	}
	return f.Close()
}

// SRT writes the lines as subtitles: a long line is split into captions of at most maxChars characters, each shown for a
// share of the time of the line proportional to its length.
func SRT(spoken []Spoken, maxChars int) string {
	var b strings.Builder
	n := 0
	for _, s := range spoken {
		chunks := splitCaption(s.Text, maxChars)
		total := 0
		for _, c := range chunks {
			total += utf8.RuneCountInString(c)
		}
		t := s.Start
		for _, c := range chunks {
			d := (s.End - s.Start) * float64(utf8.RuneCountInString(c)) / float64(max(1, total))
			n++
			fmt.Fprintf(&b, "%d\n%s --> %s\n%s\n\n", n, srtTime(t), srtTime(t+d), c)
			t += d
		}
	}
	return b.String()
}

func splitCaption(text string, maxChars int) []string {
	words := strings.Fields(text)
	var out []string
	var cur string
	for _, w := range words {
		switch {
		case cur == "":
			cur = w
		case utf8.RuneCountInString(cur)+1+utf8.RuneCountInString(w) <= maxChars:
			cur += " " + w
		default:
			out = append(out, cur)
			cur = w
		}
	}
	if cur != "" {
		out = append(out, cur)
	}
	return out
}

func srtTime(t float64) string {
	ms := int(math.Round(t * 1000))
	return fmt.Sprintf("%02d:%02d:%02d,%03d", ms/3600000, ms/60000%60, ms/1000%60, ms%1000)
}
