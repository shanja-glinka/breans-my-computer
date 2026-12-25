package meetingengine

import (
	"testing"
	"time"
)

func tone(n int) []int16 {
	s := make([]int16, n)
	for i := range s {
		s[i] = int16(1000 * (1 - 2*(i%2)))
	}
	return s
}

func TestSegmenterCutsAtPauses(t *testing.T) {
	s := newSegmenter()
	t0 := time.Unix(1000, 0)
	at := func(ms int) time.Time { return t0.Add(time.Duration(ms) * time.Millisecond) }
	if out := s.add("a", at(0), tone(8000), at(500)); out != nil {
		t.Fatal("closed early")
	}
	// A short pause stays inside the utterance, as silence.
	if out := s.add("a", at(900), tone(8000), at(1400)); out != nil {
		t.Fatal("a short pause cut")
	}
	out := s.add("a", at(3000), tone(8000), at(3500))
	if len(out) != 1 || len(out[0].samples) != 22400 || !out[0].start.Equal(at(0)) {
		t.Fatalf("after a long pause: %d pieces", len(out))
	}
	// Another track is cut on its own.
	s.add("b", at(3000), tone(100), at(3500))
	if out := s.idle(at(4000)); out != nil {
		t.Fatal("idle too early")
	}
	out = s.idle(at(6000))
	if len(out) != 1 || out[0].track != "a" || len(s.open) != 0 {
		t.Fatalf("idle: a click of 6 ms is dropped, got %d", len(out))
	}
}

func TestSegmenterBoundsAnUtterance(t *testing.T) {
	s := newSegmenter()
	sound := tone(20 * sampleRate)
	clear(sound[12*sampleRate : 12*sampleRate+sampleRate/5])
	out := s.add("a", time.Unix(0, 0), sound, time.Unix(20, 0))
	if len(out) != 1 {
		t.Fatalf("%d pieces", len(out))
	}
	if n := len(out[0].samples); n < 12*sampleRate || n > 12*sampleRate+sampleRate/5 {
		t.Fatalf("cut at %d samples, not in the pause", n)
	}
	rest := s.flush()
	if len(rest) != 1 || len(rest[0].samples)+len(out[0].samples) != len(sound) || !rest[0].start.Equal(out[0].end()) {
		t.Fatal("sound was lost at the cut")
	}
	for i := range maxTracks + 5 {
		s.add(string(rune('A'+i)), time.Unix(0, 0), tone(100), time.Unix(0, 0))
	}
	if len(s.open) != maxTracks {
		t.Fatalf("%d open tracks", len(s.open))
	}
}

func TestSpeakerIsNeverGuessed(t *testing.T) {
	a := &attendance{labels: map[string]int{"x": 2}, seg: newSegmenter()}
	u := utterance{track: "x", start: time.Unix(100, 0), samples: tone(2 * sampleRate)}
	mark := func(ms int, names ...string) { a.mark(u.start.Add(time.Duration(ms)*time.Millisecond), names) }
	if got := a.speakerOf(u); got != "Участник 2" {
		t.Fatalf("no sign: %q", got)
	}
	mark(100, "Анна")
	mark(600, "Анна", "Борис")
	mark(1100, "Борис")
	if got := a.speakerOf(u); got != "Участник 2" {
		t.Fatalf("two voices: %q", got)
	}
	a.timeline = nil
	mark(100, "Анна")
	mark(600, "Анна")
	mark(1100, "")
	if got := a.speakerOf(u); got != "Анна" {
		t.Fatalf("one voice: %q", got)
	}
	a.tracks = map[string]string{"x": "Виктор"}
	if got := a.speakerOf(u); got != "Виктор" {
		t.Fatalf("own track: %q", got)
	}
}

func TestStopPhrase(t *testing.T) {
	for _, s := range []string{"стоп конспект", "Стоп, конспект!", "пожалуйста: СТОП КОНСПЕКТ", " стоп  конспект. "} {
		if !stopRequested(s) {
			t.Errorf("%q does not stop", s)
		}
	}
	for _, s := range []string{
		"Notes ведёт конспект этой встречи. Чтобы остановить, напишите в чат «стоп конспект».",
		"стоп конспекта не будет", "стоп", "конспект стоп",
	} {
		if stopRequested(s) {
			t.Errorf("%q stops", s)
		}
	}
}
