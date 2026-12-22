package meetingengine

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"io"
	"os"
	"time"
)

// Sound of the meeting is 16 kHz mono s16le. The page script already drops silence; here each track is cut into utterances
// at the pauses, and one utterance at most is held in memory per track.
const (
	sampleRate = 16000
	// pauseCut ends an utterance when the track was silent this long.
	pauseCut = 800 * time.Millisecond
	// idleCut ends an utterance when nothing more of it arrives.
	idleCut = 1500 * time.Millisecond
	// maxUtterance bounds how late speech without a clean pause is recognised; the models want pieces under 20 s.
	maxUtterance  = 15 * sampleRate
	minUtterance  = sampleRate / 4
	maxTracks     = 64
	maxChunkBytes = 128 << 10
)

// utterance is a stretch of speech of one track.
type utterance struct {
	track   string
	start   time.Time
	samples []int16
}

func samplesDuration(n int) time.Duration { return time.Duration(n) * time.Second / sampleRate }

func (u utterance) end() time.Time { return u.start.Add(samplesDuration(len(u.samples))) }

type openUtterance struct {
	utterance
	arrived time.Time
}

// segmenter cuts the chunks of the tracks into utterances. It is not safe for concurrent use.
type segmenter struct {
	open map[string]*openUtterance
}

func newSegmenter() *segmenter { return &segmenter{open: map[string]*openUtterance{}} }

// add takes a chunk of a track that began at at, and returns the utterances this closes.
func (s *segmenter) add(track string, at time.Time, pcm []int16, now time.Time) []utterance {
	var out []utterance
	o := s.open[track]
	if o != nil {
		gap := at.Sub(o.end())
		switch {
		case gap > pauseCut:
			out = appendVoiced(out, o.utterance)
			o = nil
		case gap > 100*time.Millisecond:
			o.samples = append(o.samples, make([]int16, int(gap*sampleRate/time.Second))...)
		}
	}
	if o == nil {
		if len(s.open) >= maxTracks && s.open[track] == nil {
			return out
		}
		o = &openUtterance{track: track, start: at}
		s.open[track] = o
	}
	o.samples = append(o.samples, pcm...)
	o.arrived = now
	for len(o.samples) >= maxUtterance {
		cut := quietest(o.samples[:maxUtterance], maxUtterance-6*sampleRate)
		out = appendVoiced(out, utterance{track: track, start: o.start, samples: o.samples[:cut:cut]})
		o.start = o.start.Add(samplesDuration(cut))
		o.samples = append([]int16(nil), o.samples[cut:]...)
	}
	return out
}

// idle closes the utterances whose tracks have gone quiet.
func (s *segmenter) idle(now time.Time) []utterance {
	var out []utterance
	for track, o := range s.open {
		if now.Sub(o.arrived) >= idleCut {
			out = appendVoiced(out, o.utterance)
			delete(s.open, track)
		}
	}
	return out
}

// cut closes the utterances of the tracks match takes that are long enough to stand alone.
func (s *segmenter) cut(match func(track string) bool) []utterance {
	var out []utterance
	for track, o := range s.open {
		if len(o.samples) >= minUtterance && match(track) {
			out = append(out, o.utterance)
			delete(s.open, track)
		}
	}
	return out
}

// flush closes everything.
func (s *segmenter) flush() []utterance {
	var out []utterance
	for track, o := range s.open {
		out = appendVoiced(out, o.utterance)
		delete(s.open, track)
	}
	return out
}

func appendVoiced(out []utterance, u utterance) []utterance {
	if len(u.samples) < minUtterance {
		return out
	}
	return append(out, u)
}

// quietest is the middle of the quietest 100 ms of s at or after from, where a long utterance is cut between words.
func quietest(s []int16, from int) int {
	const window = sampleRate / 10
	best, bestEnergy := len(s), int64(-1)
	for at := max(from, 0); at+window <= len(s); at += window / 2 {
		var e int64
		for _, v := range s[at : at+window] {
			e += int64(v) * int64(v)
		}
		if bestEnergy < 0 || e < bestEnergy {
			best, bestEnergy = at+window/2, e
		}
	}
	return best
}

// louder raises quiet speech: the recognisers lose words of a faint signal.
func louder(s []int16) []int16 {
	peak := 0
	for _, v := range s {
		peak = max(peak, int(v), -int(v))
	}
	if peak == 0 || peak >= 16000 {
		return s
	}
	gain := min(29000/float64(peak), 20)
	out := make([]int16, len(s))
	for i, v := range s {
		out[i] = int16(float64(v) * gain)
	}
	return out
}

func decodePCM(b []byte) []int16 {
	out := make([]int16, len(b)/2)
	for i := range out {
		out[i] = int16(binary.LittleEndian.Uint16(b[2*i:])) //nolint:gosec // the bits of a signed sample
	}
	return out
}

// wavHeader is the header writeWAV puts before n samples.
func wavHeader(n int) []byte {
	b := make([]byte, 44)
	copy(b, "RIFF")
	binary.LittleEndian.PutUint32(b[4:], uint32(36+2*n)) //nolint:gosec // bounded by the length of a piece of audio
	copy(b[8:], "WAVEfmt ")
	binary.LittleEndian.PutUint32(b[16:], 16)
	binary.LittleEndian.PutUint16(b[20:], 1)
	binary.LittleEndian.PutUint16(b[22:], 1)
	binary.LittleEndian.PutUint32(b[24:], sampleRate)
	binary.LittleEndian.PutUint32(b[28:], 2*sampleRate)
	binary.LittleEndian.PutUint16(b[32:], 2)
	binary.LittleEndian.PutUint16(b[34:], 16)
	copy(b[36:], "data")
	binary.LittleEndian.PutUint32(b[40:], uint32(2*n)) //nolint:gosec // bounded by the length of a piece of audio
	return b
}

// storedSamples checks a stored utterance left on disk: signature, format and length exactly as writeWAV makes them.
func storedSamples(p string) (int, bool) {
	st, err := os.Lstat(p)
	if err != nil || !st.Mode().IsRegular() || st.Size() <= 44 || st.Size() > 44+2*maxUtterance || st.Size()%2 != 0 {
		return 0, false
	}
	b, err := os.ReadFile(p) //nolint:gosec // p is a file of the private meeting directory, its size checked above
	n := int(st.Size()-44) / 2
	if err != nil || !bytes.HasPrefix(b, wavHeader(n)) {
		return 0, false
	}
	return n, true
}

// writeWAV writes samples as a private 16 kHz mono WAV file.
func writeWAV(p string, s []int16) error {
	b := append(wavHeader(len(s)), make([]byte, 2*len(s))...)
	for i, v := range s {
		binary.LittleEndian.PutUint16(b[44+2*i:], uint16(v)) //nolint:gosec // the bits of a signed sample
	}
	return os.WriteFile(p, b, 0o600)
}

// wavData opens a WAV file of the form writeWAV and ffmpeg write (16 kHz mono s16le) at its samples.
func wavData(p string) (*os.File, int64, error) {
	f, err := os.Open(p) //nolint:gosec // p is a file of the private scratch or meeting directory
	if err != nil {
		return nil, 0, err
	}
	fail := func(err error) (*os.File, int64, error) {
		_ = f.Close()
		return nil, 0, fmt.Errorf("meetingengine: not a WAV file of the engine: %w", err)
	}
	var head [12]byte
	if _, err := io.ReadFull(f, head[:]); err != nil {
		return fail(err)
	}
	for {
		var chunk [8]byte
		if _, err := io.ReadFull(f, chunk[:]); err != nil {
			return fail(err)
		}
		size := int64(binary.LittleEndian.Uint32(chunk[4:]))
		if string(chunk[:4]) == "data" {
			return f, size / 2, nil
		}
		if _, err := f.Seek(size+size%2, io.SeekCurrent); err != nil {
			return fail(err)
		}
	}
}

func readWAV(p string) ([]int16, error) {
	f, n, err := wavData(p)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	b, err := io.ReadAll(io.LimitReader(f, 2*n))
	if err != nil {
		return nil, err
	}
	return decodePCM(b), nil
}
