package speechengine

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"unicode"

	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/videoengine"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/webpage"
)

// LanguageAuto chooses between the Russian model and the multilingual one by what is heard.
const LanguageAuto = "auto"

const (
	modelRussian = "ru"
	modelMulti   = "multi"
	// batchGap is the silence put between two utterances recognised by one run: longer than the pause that ends a segment.
	batchGap = SampleRate
	// maxFilePiece bounds what one run reads of a long recording.
	maxFilePiece = 600 * SampleRate
	// maxFileSeconds bounds a recording.
	maxFileSeconds = 4 * 60 * 60
	// recognizerNice lowers the priority of recognition below the meeting and the work of the owner.
	recognizerNice = 10
)

// Line is one recognised stretch of speech, in seconds from the start of the sound. Its text is untrusted data.
type Line struct {
	Start, End float64
	Text       string
}

// Recognizer runs sherpa-onnx on the computer: GigaAM for Russian, Parakeet for the other languages, silero for the pauses.
type Recognizer struct {
	Tools Toolset
	// Program is what [Toolset.Recognizer] returned: it and the models are checked once for a meeting or a recording.
	Program string
	// Scratch is a private directory for the files of one run.
	Scratch string
}

// run recognises one WAV file with one model. One recognition runs on the computer at a time.
func (r Recognizer) run(ctx context.Context, model, wav string) ([]Line, error) {
	unlock, err := webpage.LockFile(ctx, filepath.Join(filepath.Dir(r.Tools.Dir), ".asr.lock"))
	if err != nil {
		return nil, err
	}
	defer unlock()
	dir, encoder, decoder, joiner := ruDir, "encoder.int8.onnx", "decoder.onnx", "joiner.onnx"
	if model == modelMulti {
		dir, decoder, joiner = multiDir, "decoder.int8.onnx", "joiner.int8.onnx"
	}
	file := func(name string) string { return r.Tools.Path(dir + "/" + name) }
	cmd := webpage.GroupCommand(ctx, r.Program, []string{"HOME=" + r.Scratch, "TMPDIR=" + r.Scratch},
		"--print-args=false", "--silero-vad-model="+r.Tools.Path(vadPath), "--silero-vad-max-speech-duration=20",
		"--tokens="+file("tokens.txt"), "--encoder="+file(encoder), "--decoder="+file(decoder), "--joiner="+file(joiner),
		"--model-type=nemo_transducer", "--num-threads="+strconv.Itoa(min(4, max(1, runtime.NumCPU()/2))), wav)
	cmd.Dir = r.Scratch
	var out bytes.Buffer
	errb := tail{max: 600}
	cmd.Stdout, cmd.Stderr = &out, &errb
	wait, err := startGuarded(cmd)
	if err != nil {
		return nil, fmt.Errorf("speechengine: recognition did not start: %w", err)
	}
	_ = syscall.Setpriority(syscall.PRIO_PROCESS, cmd.Process.Pid, recognizerNice)
	if err := wait(); err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, fmt.Errorf("speechengine: recognition failed: %w: %s", err, errb.String())
	}
	return parseLines(out.String()), nil
}

// tail keeps the last max bytes of what a program says about itself.
type tail struct {
	max int
	mu  sync.Mutex
	b   []byte
}

func (t *tail) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.b = append(t.b, p...)
	if len(t.b) > t.max {
		t.b = append([]byte(nil), t.b[len(t.b)-t.max:]...)
	}
	return len(p), nil
}

func (t *tail) String() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return string(t.b)
}

// parseLines reads "0.102 -- 8.556: text" lines.
func parseLines(out string) []Line {
	pattern := regexp.MustCompile(`(?m)^(\d+\.\d+) -- (\d+\.\d+):[ \t]*(.*)$`)
	var lines []Line
	for _, m := range pattern.FindAllStringSubmatch(out, -1) {
		start, err1 := strconv.ParseFloat(m[1], 64)
		end, err2 := strconv.ParseFloat(m[2], 64)
		text := strings.TrimSpace(m[3])
		if err1 == nil && err2 == nil && text != "" {
			lines = append(lines, Line{start, end, text})
		}
	}
	return lines
}

// cyrillic counts the Cyrillic letters and all letters of lines.
func cyrillic(lines []Line) (cyr, letters int) {
	for _, l := range lines {
		for _, r := range l.Text {
			if unicode.IsLetter(r) {
				letters++
				if unicode.Is(unicode.Cyrillic, r) {
					cyr++
				}
			}
		}
	}
	return cyr, letters
}

// Language keeps the choice of the model of one meeting or recording.
type Language struct {
	// fixed is the model the caller asked for; empty chooses by ear.
	fixed  string
	locked string
	// heard are the letters the choice rests on; doubts counts runs whose script contradicts the choice.
	ru, other, doubts int
}

// Set applies a requested language: "" and "auto" choose by ear, "ru" is the Russian model, any other the multilingual one.
func (l *Language) Set(requested string) {
	*l = Language{}
	switch requested = strings.ToLower(strings.TrimSpace(requested)); {
	case requested == "" || requested == LanguageAuto:
	case requested == "ru" || strings.HasPrefix(requested, "ru-"):
		l.fixed = modelRussian
	default:
		l.fixed = modelMulti
	}
}

// choose picks between the two recognitions of the same sound and locks the choice after enough speech.
func (l *Language) choose(russian, multi []Line) []Line {
	cyr, letters := cyrillic(multi)
	if letters == 0 {
		cyr, letters = cyrillic(russian)
	}
	if 2*cyr > letters {
		l.ru += letters
	} else {
		l.other += letters
	}
	if l.ru+l.other >= 60 {
		l.locked = modelMulti
		if l.ru > l.other {
			l.locked = modelRussian
		}
	}
	// The one model that heard something wins over the empty answer of the other.
	if len(multi) == 0 || len(russian) > 0 && 2*cyr > letters {
		return russian
	}
	return multi
}

// check reopens the choice when what a locked model hears is in the other script three times in a row: the meeting changed
// its language.
func (l *Language) check(lines []Line) {
	cyr, letters := cyrillic(lines)
	if letters < 10 {
		return
	}
	if (l.locked == modelRussian) == (2*cyr > letters) {
		l.doubts = 0
		return
	}
	l.doubts++
	if l.doubts >= 3 {
		*l = Language{}
	}
}

// recognize runs the chosen model, or both while the language is not settled.
func (r Recognizer) recognize(ctx context.Context, l *Language, wav string) ([]Line, error) {
	if l.fixed != "" {
		return r.run(ctx, l.fixed, wav)
	}
	if l.locked != "" {
		lines, err := r.run(ctx, l.locked, wav)
		if err == nil && len(lines) == 0 {
			other := modelMulti
			if l.locked == modelMulti {
				other = modelRussian
			}
			return r.run(ctx, other, wav)
		}
		if err == nil {
			l.check(lines)
		}
		return lines, err
	}
	russian, err := r.run(ctx, modelRussian, wav)
	if err != nil {
		return nil, err
	}
	multi, err := r.run(ctx, modelMulti, wav)
	if err != nil {
		return nil, err
	}
	return l.choose(russian, multi), nil
}

// Batch recognises several utterances with one run of a model and returns the lines of each, timed from its own start.
func (r Recognizer) Batch(ctx context.Context, l *Language, utterances [][]int16) ([][]Line, error) {
	var joined []int16
	starts := make([]float64, len(utterances))
	ends := make([]float64, len(utterances))
	for i, u := range utterances {
		starts[i] = float64(len(joined)) / SampleRate
		joined = append(joined, louder(u)...)
		ends[i] = float64(len(joined)+batchGap/2) / SampleRate
		joined = append(joined, make([]int16, batchGap)...)
	}
	wav := filepath.Join(r.Scratch, "batch.wav")
	if err := WriteWAV(wav, joined); err != nil {
		return nil, err
	}
	defer func() { _ = os.Remove(wav) }()
	lines, err := r.recognize(ctx, l, wav)
	if err != nil {
		return nil, err
	}
	return split(lines, starts, ends), nil
}

// split gives each line of a joined recognition to the utterance it starts in and times it from that utterance's start;
// starts and ends are where the utterances lie in the joined sound.
func split(lines []Line, starts, ends []float64) [][]Line {
	out := make([][]Line, len(ends))
	for _, ln := range lines {
		i := 0
		for i < len(ends)-1 && ln.Start > ends[i] {
			i++
		}
		out[i] = append(out[i], Line{max(0, ln.Start-starts[i]), max(0, ln.End-starts[i]), ln.Text})
	}
	return out
}

// TranscribeOptions configure [TranscribeFile].
type TranscribeOptions struct {
	// Language is "", [LanguageAuto], "ru" or another language code.
	Language string
	// WorkDir is a private directory where the decoded sound waits for recognition; the caller drops what a crash leaves there.
	WorkDir string
}

// TranscribeFile turns a finished audio or video file into text, on the computer. ffmpeg of the video tools decodes it,
// reading only the file the caller named.
func TranscribeFile(ctx context.Context, tools Toolset, media videoengine.Toolset, input string, opts TranscribeOptions) ([]Line, error) {
	ffmpeg, err := media.FFmpeg()
	if err != nil {
		return nil, err
	}
	asr, err := tools.Recognizer()
	if err != nil {
		return nil, err
	}
	in, err := os.Open(input) //nolint:gosec // input is the recording the caller names; the caller checks that it may be read
	if err != nil {
		return nil, err
	}
	defer func() { _ = in.Close() }()
	if st, err := in.Stat(); err != nil || !st.Mode().IsRegular() {
		return nil, errors.New("speechengine: the recording is not a regular file")
	}
	scratch, err := os.MkdirTemp(opts.WorkDir, "breans-transcribe-")
	if err != nil {
		return nil, err
	}
	defer func() { _ = os.RemoveAll(scratch) }()
	wav := filepath.Join(scratch, "sound.wav")
	cmd := webpage.GroupCommand(ctx, ffmpeg, nil, "-hide_banner", "-nostdin", "-loglevel", "error",
		"-protocol_whitelist", "fd", "-fd", "3", "-i", "fd:",
		"-map", "0:a:0", "-vn", "-ac", "1", "-ar", "16000", "-t", strconv.Itoa(maxFileSeconds), "-c:a", "pcm_s16le", "-f", "wav", wav)
	cmd.ExtraFiles = []*os.File{in}
	var errb tail
	cmd.Stderr = &errb
	wait, err := startGuarded(cmd)
	if err == nil {
		err = wait()
	}
	if err != nil {
		return nil, fmt.Errorf("speechengine: the recording cannot be decoded: %w: %s", err, errb.b)
	}
	if err := os.Chmod(wav, 0o600); err != nil {
		return nil, err
	}
	var lang Language
	lang.Set(opts.Language)
	return Recognizer{Tools: tools, Program: asr, Scratch: scratch}.file(ctx, &lang, wav)
}

// file recognises a long WAV file piece by piece, cut at quiet places.
func (r Recognizer) file(ctx context.Context, l *Language, wav string) ([]Line, error) {
	f, total, err := wavData(wav)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	var out []Line
	var rest []int16
	offset := 0
	buf := make([]byte, 2*maxFilePiece)
	for {
		n, err := io.ReadFull(f, buf[:2*(maxFilePiece-len(rest))])
		if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) {
			return nil, err
		}
		rest = append(rest, DecodePCM(buf[:n])...)
		piece := rest
		if len(piece) == 0 {
			return out, nil
		}
		rest = nil
		last := err != nil || int64(offset+len(piece)) >= total
		if !last {
			cut := Quietest(piece, len(piece)-30*SampleRate)
			piece, rest = piece[:cut], append([]int16(nil), piece[cut:]...)
		}
		part := filepath.Join(r.Scratch, "piece.wav")
		if err := WriteWAV(part, louder(piece)); err != nil {
			return nil, err
		}
		// The language of a long recording is settled on its first minute.
		if l.fixed == "" && l.locked == "" {
			if err := r.settle(ctx, l, piece); err != nil {
				return nil, err
			}
		}
		lines, err := r.recognize(ctx, l, part)
		if err != nil {
			return nil, err
		}
		at := float64(offset) / SampleRate
		for _, ln := range lines {
			out = append(out, Line{at + ln.Start, at + ln.End, ln.Text})
		}
		offset += len(piece)
		if last {
			return out, nil
		}
	}
}

// settle chooses the model by the first minute of s and keeps it.
func (r Recognizer) settle(ctx context.Context, l *Language, s []int16) error {
	head := filepath.Join(r.Scratch, "head.wav")
	if err := WriteWAV(head, louder(s[:min(len(s), 60*SampleRate)])); err != nil {
		return err
	}
	defer func() { _ = os.Remove(head) }()
	if _, err := r.recognize(ctx, l, head); err != nil {
		return err
	}
	if l.locked == "" {
		l.locked = modelMulti
		if l.ru > l.other {
			l.locked = modelRussian
		}
	}
	return nil
}
