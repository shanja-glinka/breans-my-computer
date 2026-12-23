package meetingengine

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
	"time"
	"unicode"

	"github.com/shanja-glinka/agent-threads/services/main/internal/adapters/videoengine"
)

// LanguageAuto chooses between the Russian model and the multilingual one by what is heard.
const LanguageAuto = "auto"

const (
	modelRussian = "ru"
	modelMulti   = "multi"
	// batchGap is the silence put between two utterances recognised by one run: longer than the pause that ends a segment.
	batchGap = sampleRate
	// maxFilePiece bounds what one run reads of a long recording.
	maxFilePiece = 600 * sampleRate
	// maxFileSeconds bounds a recording.
	maxFileSeconds = 4 * 60 * 60
	// recognizerNice lowers the priority of recognition below the meeting and the work of the owner.
	recognizerNice = 10
)

// Segment is one recognised stretch of speech. Its text is untrusted data.
type Segment struct {
	// Start and End are seconds from the start of the meeting or of the recording.
	Start, End float64
	// At is the wall-clock start; zero for a recording.
	At time.Time
	// Track is the sound track, Speaker who is heard: a name the platform gave or "Participant N". Empty for a recording.
	Track   string
	Speaker string
	Text    string
	// Gap marks a stretch of a meeting whose speech was not written down; Text says so.
	Gap bool
}

type line struct {
	start, end float64
	text       string
}

// recognizer runs sherpa-onnx on the computer: GigaAM for Russian, Parakeet for the other languages, silero for the pauses.
type recognizer struct {
	tools Toolset
	// program is what [Toolset.Recognizer] returned: it and the models are checked once for a meeting or a recording.
	program string
	// scratch is a private directory for the files of one run.
	scratch string
}

// run recognises one WAV file with one model. One recognition runs on the computer at a time.
func (r recognizer) run(ctx context.Context, model, wav string) ([]line, error) {
	unlock, err := lockFile(ctx, filepath.Join(filepath.Dir(r.tools.Dir), ".asr.lock"))
	if err != nil {
		return nil, err
	}
	defer unlock()
	dir, encoder, decoder, joiner := ruDir, "encoder.int8.onnx", "decoder.onnx", "joiner.onnx"
	if model == modelMulti {
		dir, decoder, joiner = multiDir, "decoder.int8.onnx", "joiner.int8.onnx"
	}
	file := func(name string) string { return r.tools.Path(dir + "/" + name) }
	cmd := groupCommand(ctx, r.program, []string{"HOME=" + r.scratch, "TMPDIR=" + r.scratch},
		"--print-args=false", "--silero-vad-model="+r.tools.Path(vadPath), "--silero-vad-max-speech-duration=20",
		"--tokens="+file("tokens.txt"), "--encoder="+file(encoder), "--decoder="+file(decoder), "--joiner="+file(joiner),
		"--model-type=nemo_transducer", "--num-threads="+strconv.Itoa(min(4, max(1, runtime.NumCPU()/2))), wav)
	cmd.Dir = r.scratch
	var out bytes.Buffer
	errb := tail{max: 600}
	cmd.Stdout, cmd.Stderr = &out, &errb
	wait, err := startGuarded(cmd)
	if err != nil {
		return nil, fmt.Errorf("meetingengine: recognition did not start: %w", err)
	}
	_ = syscall.Setpriority(syscall.PRIO_PROCESS, cmd.Process.Pid, recognizerNice)
	if err := wait(); err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, fmt.Errorf("meetingengine: recognition failed: %w: %s", err, errb.String())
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
func parseLines(out string) []line {
	pattern := regexp.MustCompile(`(?m)^(\d+\.\d+) -- (\d+\.\d+):[ \t]*(.*)$`)
	var lines []line
	for _, m := range pattern.FindAllStringSubmatch(out, -1) {
		start, err1 := strconv.ParseFloat(m[1], 64)
		end, err2 := strconv.ParseFloat(m[2], 64)
		text := strings.TrimSpace(m[3])
		if err1 == nil && err2 == nil && text != "" {
			lines = append(lines, line{start, end, text})
		}
	}
	return lines
}

// cyrillic counts the Cyrillic letters and all letters of lines.
func cyrillic(lines []line) (cyr, letters int) {
	for _, l := range lines {
		for _, r := range l.text {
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

// language keeps the choice of the model of one meeting or recording.
type language struct {
	// fixed is the model the caller asked for; empty chooses by ear.
	fixed  string
	locked string
	// heard are the letters the choice rests on; doubts counts runs whose script contradicts the choice.
	ru, other, doubts int
}

// set applies a requested language: "" and "auto" choose by ear, "ru" is the Russian model, any other the multilingual one.
func (l *language) set(requested string) {
	*l = language{}
	switch requested = strings.ToLower(strings.TrimSpace(requested)); {
	case requested == "" || requested == LanguageAuto:
	case requested == "ru" || strings.HasPrefix(requested, "ru-"):
		l.fixed = modelRussian
	default:
		l.fixed = modelMulti
	}
}

// choose picks between the two recognitions of the same sound and locks the choice after enough speech.
func (l *language) choose(russian, multi []line) []line {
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
func (l *language) check(lines []line) {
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
		*l = language{}
	}
}

// recognize runs the chosen model, or both while the language is not settled.
func (r recognizer) recognize(ctx context.Context, l *language, wav string) ([]line, error) {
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

// batch recognises several utterances with one run of a model and returns the lines of each, timed from its own start.
func (r recognizer) batch(ctx context.Context, l *language, utterances [][]int16) ([][]line, error) {
	var joined []int16
	starts := make([]float64, len(utterances))
	ends := make([]float64, len(utterances))
	for i, u := range utterances {
		starts[i] = float64(len(joined)) / sampleRate
		joined = append(joined, louder(u)...)
		ends[i] = float64(len(joined)+batchGap/2) / sampleRate
		joined = append(joined, make([]int16, batchGap)...)
	}
	wav := filepath.Join(r.scratch, "batch.wav")
	if err := writeWAV(wav, joined); err != nil {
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
func split(lines []line, starts, ends []float64) [][]line {
	out := make([][]line, len(ends))
	for _, ln := range lines {
		i := 0
		for i < len(ends)-1 && ln.start > ends[i] {
			i++
		}
		out[i] = append(out[i], line{max(0, ln.start-starts[i]), max(0, ln.end-starts[i]), ln.text})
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

// TranscribeFile turns a finished audio or video file into segments, on the computer. ffmpeg of the video tools decodes it,
// reading only the file the caller named.
func TranscribeFile(ctx context.Context, tools Toolset, media videoengine.Toolset, input string, opts TranscribeOptions) ([]Segment, error) {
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
		return nil, errors.New("meetingengine: the recording is not a regular file")
	}
	scratch, err := os.MkdirTemp(opts.WorkDir, "breans-transcribe-")
	if err != nil {
		return nil, err
	}
	defer func() { _ = os.RemoveAll(scratch) }()
	wav := filepath.Join(scratch, "sound.wav")
	cmd := groupCommand(ctx, ffmpeg, nil, "-hide_banner", "-nostdin", "-loglevel", "error",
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
		return nil, fmt.Errorf("meetingengine: the recording cannot be decoded: %w: %s", err, errb.b)
	}
	if err := os.Chmod(wav, 0o600); err != nil {
		return nil, err
	}
	var lang language
	lang.set(opts.Language)
	return recognizer{tools: tools, program: asr, scratch: scratch}.file(ctx, &lang, wav)
}

// file recognises a long WAV file piece by piece, cut at quiet places.
func (r recognizer) file(ctx context.Context, l *language, wav string) ([]Segment, error) {
	f, total, err := wavData(wav)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	var out []Segment
	var rest []int16
	offset := 0
	buf := make([]byte, 2*maxFilePiece)
	for {
		n, err := io.ReadFull(f, buf[:2*(maxFilePiece-len(rest))])
		if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) {
			return nil, err
		}
		rest = append(rest, decodePCM(buf[:n])...)
		piece := rest
		if len(piece) == 0 {
			return out, nil
		}
		rest = nil
		last := err != nil || int64(offset+len(piece)) >= total
		if !last {
			cut := quietest(piece, len(piece)-30*sampleRate)
			piece, rest = piece[:cut], append([]int16(nil), piece[cut:]...)
		}
		part := filepath.Join(r.scratch, "piece.wav")
		if err := writeWAV(part, louder(piece)); err != nil {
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
		at := float64(offset) / sampleRate
		for _, ln := range lines {
			out = append(out, Segment{Start: at + ln.start, End: at + ln.end, Text: ln.text})
		}
		offset += len(piece)
		if last {
			return out, nil
		}
	}
}

// settle chooses the model by the first minute of s and keeps it.
func (r recognizer) settle(ctx context.Context, l *language, s []int16) error {
	head := filepath.Join(r.scratch, "head.wav")
	if err := writeWAV(head, louder(s[:min(len(s), 60*sampleRate)])); err != nil {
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
