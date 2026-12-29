package meetingengine

import (
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/speechengine"
)

type fakeMeeting struct {
	join     error
	alone    bool
	known    bool
	chat     [][]ChatMessage
	sent     []string
	left     bool
	ended    bool
	onInside func()
	// announce is what Announce answers; during runs while the announcement is on its way.
	announce error
	during   func()
}

func (f *fakeMeeting) Announce(_ context.Context, s string) error {
	if f.during != nil {
		f.during()
	}
	f.sent = append(f.sent, s)
	return f.announce
}

func (f *fakeMeeting) Join(_ context.Context, _ string, report func(Phase)) error {
	report(PhaseJoining)
	return f.join
}

func (f *fakeMeeting) Participants(context.Context) (names []string, count int, known bool) {
	if f.alone {
		return nil, 0, f.known
	}
	return []string{"Анна"}, 1, f.known
}
func (f *fakeMeeting) Speaking(context.Context) []string            { return nil }
func (f *fakeMeeting) TrackNames(context.Context) map[string]string { return nil }
func (f *fakeMeeting) SendChat(_ context.Context, s string) error {
	f.sent = append(f.sent, s)
	return nil
}

func (f *fakeMeeting) ReadChat(context.Context) ([]ChatMessage, error) {
	if len(f.chat) == 0 {
		return nil, nil
	}
	out := f.chat[0]
	f.chat = f.chat[1:]
	return out, nil
}

func (f *fakeMeeting) Ended(context.Context) (Reason, bool, error) {
	if f.onInside != nil {
		f.onInside()
		f.onInside = nil
	}
	if f.ended {
		return ReasonEnded, true, nil
	}
	return "", false, nil
}
func (f *fakeMeeting) Leave(context.Context) error { f.left = true; return nil }

type memorySink struct {
	mu     sync.Mutex
	states []Status
	said   []Segment
	chat   []ChatMessage
}

func (s *memorySink) State(v Status) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.states = append(s.states, v)
	return nil
}

func (s *memorySink) Utterance(v Segment) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.said = append(s.said, v)
	return nil
}

func (s *memorySink) Chat(v ChatMessage) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.chat = append(s.chat, v)
	return nil
}

func (s *memorySink) last() Status { return s.states[len(s.states)-1] }

func attendanceFor(t *testing.T, req Request, sink Sink) *attendance {
	t.Helper()
	req.Name = "Notes bot"
	if req.WorkDir == "" {
		req.WorkDir = t.TempDir()
	}
	a, err := newAttendance(req, sink)
	if err != nil {
		t.Fatal(err)
	}
	a.tick = 5 * time.Millisecond
	a.transcribe = func(_ context.Context, sound [][]int16) ([][]speechengine.Line, error) {
		out := make([][]speechengine.Line, len(sound))
		for i := range sound {
			out[i] = []speechengine.Line{{Start: 0.1, End: 0.6, Text: "сказано"}}
		}
		return out, nil
	}
	return a
}

func noShot(context.Context) ([]byte, error) { return []byte("png"), nil }

func run(t *testing.T, a *attendance, f *fakeMeeting) error {
	t.Helper()
	ctx, done := context.WithTimeout(context.Background(), 10*time.Second)
	defer done()
	return a.attend(ctx, f, noShot)
}

func TestMeetingEnds(t *testing.T) {
	own := ChatMessage{Sender: "You", Text: "Notes bot ведёт конспект этой встречи. Чтобы остановить, напишите в чат «стоп конспект»."}
	for name, c := range map[string]struct {
		req  Request
		f    *fakeMeeting
		want Reason
		left bool
	}{
		"the page ends":        {Request{}, &fakeMeeting{ended: true}, ReasonEnded, false},
		"stop phrase":          {Request{}, &fakeMeeting{chat: [][]ChatMessage{nil, {own}, {{Sender: "Анна", Text: "Стоп конспект"}}}}, ReasonStopPhrase, true},
		"alone":                {Request{AloneLimit: 30 * time.Millisecond}, &fakeMeeting{alone: true, known: true}, ReasonAlone, true},
		"unknown is not alone": {Request{AloneLimit: time.Millisecond, MaxDuration: 100 * time.Millisecond}, &fakeMeeting{alone: true}, ReasonTooLong, true},
		"too long":             {Request{MaxDuration: 30 * time.Millisecond}, &fakeMeeting{}, ReasonTooLong, true},
	} {
		t.Run(name, func(t *testing.T) {
			sink := &memorySink{}
			if err := run(t, attendanceFor(t, c.req, sink), c.f); err != nil {
				t.Fatal(err)
			}
			if got := sink.last(); got.Phase != PhaseEnded || got.Reason != c.want || c.f.left != c.left {
				t.Fatalf("%s %s left=%v", got.Phase, got.Reason, c.f.left)
			}
			if len(c.f.sent) != 1 || !strings.Contains(c.f.sent[0], StopPhrase) {
				t.Fatalf("announcement %q", c.f.sent)
			}
			for _, m := range sink.chat {
				if m.Sender == "You" {
					t.Error("the bot's own message was reported")
				}
			}
		})
	}
}

func TestOwnerCommands(t *testing.T) {
	control := make(chan Command, 2)
	control <- Command{Say: "Иду"}
	control <- Command{Leave: true}
	sink, f := &memorySink{}, &fakeMeeting{}
	if err := run(t, attendanceFor(t, Request{Control: control}, sink), f); err != nil {
		t.Fatal(err)
	}
	if sink.last().Reason != ReasonLeft || len(f.sent) != 2 || f.sent[1] != "Иду" || !f.left {
		t.Fatalf("%s %q", sink.last().Reason, f.sent)
	}
}

func TestRefusalIsReportedWithAPicture(t *testing.T) {
	sink := &memorySink{}
	a := attendanceFor(t, Request{}, sink)
	err := run(t, a, &fakeMeeting{join: refused(ReasonCaptcha)})
	var r *Refusal
	got := sink.last()
	if !errors.As(err, &r) || got.Phase != PhaseRefused || got.Reason != ReasonCaptcha || got.Screenshot == "" {
		t.Fatalf("%v %+v", err, got)
	}
	if st, err := os.Stat(got.Screenshot); err != nil || st.Mode().Perm() != 0o600 {
		t.Fatal("the picture", err)
	}
}

func chunk(track string, samples int) string {
	raw := make([]byte, 2*samples)
	for i := range samples {
		binary.LittleEndian.PutUint16(raw[2*i:], uint16(500))
	}
	b, _ := json.Marshal(map[string]any{"type": "audio", "id": track, "t": time.Now().UnixMilli(), "pcm": base64.StdEncoding.EncodeToString(raw)})
	return string(b)
}

func TestSoundBecomesUtterancesAndIsDeleted(t *testing.T) {
	dir := t.TempDir()
	// Sound an earlier run left is taken up.
	if err := os.MkdirAll(filepath.Join(dir, "audio"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := speechengine.WriteWAV(filepath.Join(dir, "audio", "1000-3.wav"), tone(sampleRate)); err != nil {
		t.Fatal(err)
	}
	control := make(chan Command, 1)
	sink := &memorySink{}
	a := attendanceFor(t, Request{WorkDir: dir, Control: control}, sink)
	// Sound of the waiting room is not kept.
	a.receive(chunk("early", sampleRate))
	a.receive("not json")
	a.receive(`{"type":"audio","id":"","pcm":"!!"}`)
	f := &fakeMeeting{}
	f.onInside = func() {
		a.receive(`{"type":"speaking","names":["Анна"]}`)
		a.receive(chunk("t1", sampleRate))
		control <- Command{Leave: true}
	}
	if err := run(t, a, f); err != nil {
		t.Fatal(err)
	}
	if len(sink.said) != 2 {
		t.Fatalf("%d utterances: %+v", len(sink.said), sink.said)
	}
	if sink.said[0].Speaker != "Участник 3" || sink.said[1].Speaker != "Анна" || sink.said[1].Track != "t1" || sink.said[1].End <= sink.said[1].Start {
		t.Fatalf("%+v", sink.said)
	}
	if left, _ := filepath.Glob(filepath.Join(dir, "audio", "*")); len(left) != 0 {
		t.Fatalf("sound left on disk: %v", left)
	}
}

func TestAccountMeetingKeepsNothingBeforeTheAnnouncement(t *testing.T) {
	for name, c := range map[string]struct {
		announce error
		want     Reason
		said     int
		kept     int
	}{
		"shown":     {nil, ReasonLeft, 2, 0},
		"not shown": {errNoChat, ReasonAnnouncementFailed, 0, 1},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.MkdirAll(filepath.Join(dir, "audio"), 0o700); err != nil {
				t.Fatal(err)
			}
			// Sound an earlier run left is not touched by a run that may not take notes.
			if err := speechengine.WriteWAV(filepath.Join(dir, "audio", "1000-3.wav"), tone(sampleRate)); err != nil {
				t.Fatal(err)
			}
			control := make(chan Command, 1)
			sink := &memorySink{}
			a := attendanceFor(t, Request{WorkDir: dir, ProfileDir: "/profile", Control: control, Origin: time.Now()}, sink)
			f := &fakeMeeting{announce: c.announce}
			f.during = func() { a.receive(chunk("before", sampleRate)) }
			f.onInside = func() {
				a.receive(chunk("after", sampleRate))
				control <- Command{Leave: true}
			}
			if err := run(t, a, f); err != nil {
				t.Fatal(err)
			}
			if sink.last().Reason != c.want || !f.left || len(f.sent) != 1 {
				t.Fatalf("%s left=%v sent=%q", sink.last().Reason, f.left, f.sent)
			}
			for _, s := range sink.said {
				if s.Track == "before" {
					t.Error("sound from before the announcement was kept")
				}
			}
			left, _ := filepath.Glob(filepath.Join(dir, "audio", "*"))
			if len(sink.said) != c.said || len(left) != c.kept {
				t.Fatalf("%d utterances, %d files left", len(sink.said), len(left))
			}
		})
	}
}

func TestQueuedSpeakersAndOffsets(t *testing.T) {
	sink := &memorySink{}
	origin := time.Unix(100, 0)
	a := attendanceFor(t, Request{Origin: origin}, sink)
	for i, speaker := range []string{"Alice", "Bob"} {
		path := filepath.Join(a.audio, speaker+".wav")
		if err := speechengine.WriteWAV(path, tone(sampleRate)); err != nil {
			t.Fatal(err)
		}
		a.queue = append(a.queue, piece{path: path, samples: sampleRate, start: origin.Add(time.Duration(i+1) * time.Second), speaker: speaker, track: speaker})
	}
	a.recognizeQueued(t.Context())
	if len(sink.said) != 2 {
		t.Fatal(sink.said)
	}
	for i, speaker := range []string{"Alice", "Bob"} {
		got := sink.said[i]
		if got.Speaker != speaker || got.Track != speaker || got.Start != float64(i+1)+0.1 || got.At != origin.Add(time.Duration(i+1)*time.Second+100*time.Millisecond) {
			t.Fatalf("%+v", got)
		}
	}
}

func TestBatchRetryKeepsDeliveredPrefix(t *testing.T) {
	sink := &memorySink{}
	a := attendanceFor(t, Request{}, sink)
	for _, speaker := range []string{"Alice", "Bob"} {
		path := filepath.Join(a.audio, speaker+".wav")
		if err := speechengine.WriteWAV(path, tone(sampleRate)); err != nil {
			t.Fatal(err)
		}
		a.queue = append(a.queue, piece{path: path, samples: sampleRate, start: time.Unix(1, 0), speaker: speaker})
	}
	ok := a.transcribe
	a.transcribe = func(ctx context.Context, sound [][]int16) ([][]speechengine.Line, error) {
		heard, _ := ok(ctx, sound[:1])
		return heard, speechengine.Failure("queue_full")
	}
	a.recognizeQueued(t.Context())
	if len(a.queue) != 1 || a.queue[0].speaker != "Bob" || len(sink.said) != 1 || sink.said[0].Speaker != "Alice" {
		t.Fatal(a.queue, sink.said)
	}
	a.transcribe = ok
	a.recognizeQueued(t.Context())
	if len(sink.said) != 2 || sink.said[1].Speaker != "Bob" {
		t.Fatal(sink.said)
	}
}
