package meetingengine

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/speechengine"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/webpage"
)

// hooked is a fake meeting that lets a test speak at chosen moments.
type hooked struct {
	fakeMeeting
	onSend  func()
	onLeave func()
	ends    func() (Reason, bool, error)
}

func (h *hooked) SendChat(ctx context.Context, s string) error {
	if h.onSend != nil {
		h.onSend()
	}
	return h.fakeMeeting.SendChat(ctx, s)
}

func (h *hooked) Leave(ctx context.Context) error {
	if h.onLeave != nil {
		h.onLeave()
	}
	return h.fakeMeeting.Leave(ctx)
}

func (h *hooked) Ended(ctx context.Context) (Reason, bool, error) {
	if h.ends != nil {
		return h.ends()
	}
	return h.fakeMeeting.Ended(ctx)
}

func tracksOf(said []Segment) string {
	var out []string
	for _, s := range said {
		out = append(out, s.Track)
	}
	return strings.Join(out, ",")
}

func TestSoundIsKeptOnlyBetweenTheAnnouncementAndTheEnd(t *testing.T) {
	for name, end := range map[string]Command{"leave": {Leave: true}, "stop phrase": {}} {
		t.Run(name, func(t *testing.T) {
			control := make(chan Command, 1)
			sink := &memorySink{}
			a := attendanceFor(t, Request{Control: control}, sink)
			f := &hooked{}
			f.onSend = func() { a.receive(chunk("before", sampleRate)) }
			f.onLeave = func() { a.receive(chunk("after", sampleRate)) }
			f.onInside = func() {
				// The boundary is moved ahead of the chunk: it then began before the intake opened.
				a.mu.Lock()
				a.since = time.Now().Add(time.Second)
				a.mu.Unlock()
				a.receive(chunk("began-before", sampleRate))
				a.mu.Lock()
				a.since = time.Time{}
				a.mu.Unlock()
				a.receive(chunk("kept", sampleRate))
				if end.Leave {
					control <- end
				} else {
					f.chat = [][]ChatMessage{{{Sender: "Notes bot fan", Text: "стоп конспект"}}}
				}
			}
			ctx, done := context.WithTimeout(context.Background(), 10*time.Second)
			defer done()
			if err := a.attend(ctx, f, noShot); err != nil {
				t.Fatal(err)
			}
			want := ReasonLeft
			if !end.Leave {
				want = ReasonStopPhrase
			}
			if got := tracksOf(sink.said); got != "kept" || sink.last().Reason != want {
				t.Fatalf("kept %q, ended %s", got, sink.last().Reason)
			}
		})
	}
}

func TestBlankSayDoesNotOwnTheChat(t *testing.T) {
	a := attendanceFor(t, Request{}, &memorySink{})
	a.say(context.Background(), &fakeMeeting{}, " \n ")
	for _, sender := range []string{"Анна", "Notes bot fan"} {
		if a.own(ChatMessage{Sender: sender, Text: "стоп конспект"}) {
			t.Fatalf("%s is taken for the bot", sender)
		}
	}
}

func TestChatHistoryAndRepeats(t *testing.T) {
	const hello = "Notes bot ведёт конспект"
	stop := func(id any) chatEntry {
		return chatEntry{ID: id, Sender: "Анна", Text: "стоп конспект"}
	}
	mine := chatEntry{ID: "mine", Sender: "Notes bot", Text: hello}
	texts := func(m []ChatMessage) int {
		n := 0
		for _, v := range m {
			if v.Text == "стоп конспект" {
				n++
			}
		}
		return n
	}
	for name, id := range map[string]func(int) any{
		"ids": func(i int) any { return i }, "no ids": func(int) any { return nil },
	} {
		t.Run(name, func(t *testing.T) {
			m := &pageMeeting{seen: map[string]int{}}
			m.fresh(nil, true) // the panel is open and its history has not arrived yet
			m.wrote(hello)
			if got := m.fresh([]chatEntry{stop(id(1)), mine}, true); texts(got) != 0 {
				t.Fatalf("history that loaded late: %+v", got)
			}
			if got := m.fresh([]chatEntry{stop(id(1)), mine, stop(id(2))}, true); texts(got) != 1 {
				t.Fatalf("the same words again: %+v", got)
			}
		})
	}
	m := &pageMeeting{seen: map[string]int{}}
	m.fresh(nil, true)
	for i := range maxChatKeys + 100 {
		if got := m.fresh([]chatEntry{{ID: i, Sender: "Анна", Text: "ещё"}}, true); len(got) != 1 {
			t.Fatalf("message %d: %+v", i, got)
		}
	}
	if len(m.seen) > maxChatKeys {
		t.Fatalf("%d keys", len(m.seen))
	}
}

func TestCanonicalLinkParsesToItself(t *testing.T) {
	link, err := ParseLink("https://zoom.us/j/10000000001?pwd=abc")
	if err != nil {
		t.Fatal(err)
	}
	if again, err := ParseLink(link.URL); err != nil || again != link {
		t.Fatalf("%s: %v %v", link, again, err)
	}
}

// onPage opens html in the test browser and drives it with the adapter of s.
func onPage(ctx context.Context, t *testing.T, s spec, html, script string, got *received) *pageMeeting {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte(html))
	}))
	t.Cleanup(srv.Close)
	b, err := webpage.Launch(ctx, webpage.Options{
		Executable: testProgram(t), Lang: "en-US", Binding: bindingName, Script: pageScript(script), OnBinding: got.add,
		Allow: func(u string) bool { return strings.HasPrefix(u, srv.URL+"/") },
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(b.Close)
	if err := b.Navigate(ctx, srv.URL+"/"); err != nil {
		t.Fatal(err)
	}
	time.Sleep(time.Second)
	m := newPageMeeting(b, Link{}, s)
	m.name = "Notes bot"
	return m
}

func TestOthersAreCountedOnce(t *testing.T) {
	testProgram(t)
	ctx, done := context.WithTimeout(context.Background(), time.Minute)
	defer done()
	telemost := telemostSpec()
	telemost.participantsJS = "window.people" // the page script lists the others only
	meet := meetSpec()
	meet.participantsJS = "window.all"
	m := onPage(ctx, t, telemost, `<script>window.people = ['Notes bot fan']; window.all = ['Owner account', 'Анна'];</script>`, "{}", &received{})
	for name, s := range map[string]spec{"telemost": telemost, "meet": meet} {
		m.spec, m.account = s, true
		if _, count, known := m.Participants(ctx); count != 1 || !known {
			t.Errorf("%s: %d others, known %v", name, count, known)
		}
	}
	m.spec = teamsSpec()
	if _, count, known := m.Participants(ctx); count != 0 || !known {
		t.Errorf("teams without tiles and tracks: %d, known %v", count, known)
	}
	if err := m.b.Eval(ctx, m.b.PageSession(), `document.body.innerHTML = '<div data-stream-type="Video" data-tid="x">Анна</div>'`, nil); err != nil {
		t.Fatal(err)
	}
	if _, _, known := m.Participants(ctx); known {
		t.Error("teams with a tile of another one is taken for alone")
	}
}

func TestRefusalAndLostMembershipEndAMeeting(t *testing.T) {
	testProgram(t)
	ctx, done := context.WithTimeout(context.Background(), time.Minute)
	defer done()
	const call = `<button class="hangup-button">x</button><script>window.APP = {conference: {_room: {isJoined: () => window.joined !== false}}};</script>`
	m := onPage(ctx, t, jitsiSpec(), call, "{}", &received{})
	if _, ended, _ := m.Ended(ctx); ended {
		t.Fatal("a live meeting ended")
	}
	if err := m.b.Eval(ctx, m.b.PageSession(), "window.joined = false", nil); err != nil {
		t.Fatal(err)
	}
	for i := 1; i <= 30; i++ {
		reason, ended, _ := m.Ended(ctx)
		if ended != (i == 30) || ended && reason != ReasonLayoutChanged {
			t.Fatalf("look %d without membership: %v %s", i, ended, reason)
		}
	}
	m.misses = 0
	if err := m.b.Eval(ctx, m.b.PageSession(), "window.joined = true; document.body.append('You have been kicked')", nil); err != nil {
		t.Fatal(err)
	}
	m.Ended(ctx) //nolint:errcheck // the second look decides
	if reason, ended, _ := m.Ended(ctx); !ended || reason != ReasonBlocked {
		t.Fatalf("a refusal beside the controls: %v %s", ended, reason)
	}
	s := jitsiSpec()
	if phase, reason := decide(s, look{hits: map[string]bool{"inside": true, "insideJS": true, "refusal2": true}}); phase != PhaseRefused || reason != ReasonBlocked {
		t.Fatalf("%s %s", phase, reason)
	}
}

func TestLostPageEndsOnlyASilentMeeting(t *testing.T) {
	sink := &memorySink{}
	a := attendanceFor(t, Request{MaxDuration: 10 * time.Hour}, sink)
	if a.req.MaxDuration != 4*time.Hour {
		t.Fatalf("the limit: %s", a.req.MaxDuration)
	}
	looks := 0
	f := &hooked{}
	f.ends = func() (Reason, bool, error) {
		looks++
		if looks < 10 {
			a.receive(chunk("live", sampleRate/10))
		}
		return ReasonLayoutChanged, true, nil
	}
	if err := a.attend(context.Background(), f, noShot); err != nil {
		t.Fatal(err)
	}
	if looks < 10 || sink.last().Reason != ReasonLayoutChanged {
		t.Fatalf("%d looks, %s", looks, sink.last().Reason)
	}
}

func TestMixedTrackIsCutWhereTheSpeakerChanges(t *testing.T) {
	a := attendanceFor(t, Request{}, &memorySink{})
	a.listening = true
	a.receive(`{"type":"speaking","names":["Анна"]}`)
	a.receive(chunk("mix", sampleRate))
	a.receive(`{"type":"speaking","names":["Борис"]}`)
	a.receive(chunk("mix", sampleRate))
	a.mu.Lock()
	a.store(a.seg.flush())
	a.mu.Unlock()
	if len(a.queue) != 2 || a.queue[0].speaker != "Анна" || a.queue[0].samples != sampleRate {
		t.Fatalf("%+v", a.queue)
	}
}

func TestTelemostTakesAMarkBackAtOnce(t *testing.T) {
	testProgram(t)
	ctx, done := context.WithTimeout(context.Background(), time.Minute)
	defer done()
	const page = `<script>
const s = new WebSocket('ws://127.0.0.1:1/');
const say = (m) => s.dispatchEvent(new MessageEvent('message', {data: JSON.stringify(m)}));
say({upsertDescription: {description: [{id: 'a', meta: {name: 'Анна'}}]}});
say({slotsConfig: {slots: [{participant: {participantId: 'a'}, vad: true}]}});
say({removeDescription: {descriptionId: ['a']}});
</script>`
	got := &received{}
	onPage(ctx, t, telemostSpec(), page, `{"telemost":true}`, got)
	got.mu.Lock()
	defer got.mu.Unlock()
	if len(got.msgs) != 2 || !strings.Contains(got.msgs[0], "Анна") || !strings.Contains(got.msgs[1], `"names":[]`) {
		t.Fatalf("%q", got.msgs)
	}
}

func TestMissingSpeechIsMarked(t *testing.T) {
	stored := func(t *testing.T, dir string) int {
		t.Helper()
		left, err := filepath.Glob(filepath.Join(dir, "audio", "*"))
		if err != nil {
			t.Fatal(err)
		}
		return len(left)
	}
	prepare := func(t *testing.T, sink Sink, files int) (*attendance, string) {
		t.Helper()
		dir := t.TempDir()
		if err := os.MkdirAll(filepath.Join(dir, "audio"), 0o700); err != nil {
			t.Fatal(err)
		}
		for i := range files {
			if err := speechengine.WriteWAV(filepath.Join(dir, "audio", string(rune('1'+i))+"000-1.wav"), tone(sampleRate)); err != nil {
				t.Fatal(err)
			}
		}
		return attendanceFor(t, Request{WorkDir: dir}, sink), dir
	}
	t.Run("recognition fails", func(t *testing.T) {
		sink := &memorySink{}
		a, dir := prepare(t, sink, 2)
		a.transcribe = func(context.Context, *speechengine.Language, [][]int16) ([][]speechengine.Line, error) {
			return nil, errors.New("no")
		}
		for a.pending() {
			a.recognizeQueued(context.Background())
		}
		if len(sink.said) != 1 || !sink.said[0].Gap || sink.said[0].End-sink.said[0].Start != 2 || stored(t, dir) != 0 {
			t.Fatalf("%+v", sink.said)
		}
	})
	t.Run("too much waits", func(t *testing.T) {
		sink := &memorySink{}
		a, dir := prepare(t, sink, 3)
		a.backlog = sampleRate
		a.trim()
		a.recognizeQueued(context.Background())
		if len(sink.said) != 2 || !sink.said[0].Gap || sink.said[1].Gap || stored(t, dir) != 0 {
			t.Fatalf("%+v", sink.said)
		}
	})
	t.Run("broken file", func(t *testing.T) {
		dir := t.TempDir()
		if err := os.MkdirAll(filepath.Join(dir, "audio"), 0o700); err != nil {
			t.Fatal(err)
		}
		whole := filepath.Join(dir, "audio", "1000-1.wav")
		if err := speechengine.WriteWAV(whole, tone(sampleRate)); err != nil {
			t.Fatal(err)
		}
		if err := os.Truncate(whole, 1000); err != nil {
			t.Fatal(err)
		}
		sink := &memorySink{}
		a := attendanceFor(t, Request{WorkDir: dir}, sink)
		a.recognizeQueued(context.Background())
		if len(sink.said) != 1 || !sink.said[0].Gap || stored(t, dir) != 0 {
			t.Fatalf("%+v", sink.said)
		}
	})
	t.Run("the sink fails", func(t *testing.T) {
		a, dir := prepare(t, &deafSink{}, 2)
		a.recognizeQueued(context.Background())
		if a.failed() == nil || stored(t, dir) != 2 {
			t.Fatalf("%v, %d files", a.failed(), stored(t, dir))
		}
	})
}

type deafSink struct{ memorySink }

func (*deafSink) Utterance(Segment) error { return errors.New("the transcript cannot be written") }
