package meetingengine

import (
	"bytes"
	"os"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/speechengine"
)

// Sound of the meeting is 16 kHz mono s16le. The page script already drops silence; here each track is cut into utterances
// at the pauses, and one utterance at most is held in memory per track.
const (
	sampleRate = speechengine.SampleRate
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
		cut := speechengine.Quietest(o.samples[:maxUtterance], maxUtterance-6*sampleRate)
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

// storedSamples checks a stored utterance left on disk: signature, format and length exactly as speechengine.WriteWAV makes them.
func storedSamples(p string) (int, bool) {
	st, err := os.Lstat(p)
	if err != nil || !st.Mode().IsRegular() || st.Size() <= 44 || st.Size() > 44+2*maxUtterance || st.Size()%2 != 0 {
		return 0, false
	}
	b, err := os.ReadFile(p) //nolint:gosec // p is a file of the private meeting directory, its size checked above
	n := int(st.Size()-44) / 2
	if err != nil || !bytes.HasPrefix(b, speechengine.WAVHeader(n)) {
		return 0, false
	}
	return n, true
}
