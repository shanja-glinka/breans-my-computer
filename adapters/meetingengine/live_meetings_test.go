//go:build live

package meetingengine

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/webpage"
)

var (
	liveURL  = flag.String("live.url", "", "page to look at in TestLiveLook")
	liveWait = flag.Duration("live.wait", 12*time.Second, "how long TestLiveLook lets the page settle")
	// liveAccount runs the bot of TestLiveJitsi as under a sign-in: the full browser with a kept profile.
	liveAccount = flag.Bool("live.account", false, "TestLiveJitsi attends with the full browser and a profile")
	liveDo      = flag.String("live.click", "", "regular expressions of buttons TestLiveLook presses in turn, separated by ;")
)

// logSink writes what the bot reports.
type logSink struct {
	t  *testing.T
	mu sync.Mutex
	// said and states are kept for the assertions.
	said   []Segment
	states []Status
	chat   []ChatMessage
	inside chan struct{}
	once   sync.Once
}

func (s *logSink) State(v Status) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.states = append(s.states, v)
	shot := ""
	if v.Screenshot != "" {
		shot = v.Screenshot
	}
	s.t.Logf("state %s %s %s %v %s", v.Phase, v.Reason, v.Detail, v.Participants, shot)
	if v.Phase == PhaseInMeeting {
		s.once.Do(func() { close(s.inside) })
	}
	return nil
}

func (s *logSink) Utterance(v Segment) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.said = append(s.said, v)
	s.t.Logf("said %.2f-%.2f [%s] %s", v.Start, v.End, v.Speaker, v.Text)
	return nil
}

func (s *logSink) Chat(v ChatMessage) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.chat = append(s.chat, v)
	s.t.Logf("chat [%s] %s", v.Sender, v.Text)
	return nil
}

func keepShot(t *testing.T, b *webpage.Browser, name string) {
	t.Helper()
	png, err := b.Screenshot(context.Background())
	if err != nil {
		t.Log("no picture:", err)
		return
	}
	p := filepath.Join(*liveDir, "shots", name+".png")
	_ = os.MkdirAll(filepath.Dir(p), 0o700)
	_ = os.WriteFile(p, png, 0o600)
	t.Log("picture", p)
}

// speakerBrowser is a second guest that plays a sound file as its microphone.
func speakerBrowser(ctx context.Context, t *testing.T, tools Toolset, link Link, wav string) (*webpage.Browser, *pageMeeting) {
	t.Helper()
	program, err := tools.Browser()
	if err != nil {
		t.Fatal(err)
	}
	s, _ := specFor(link.Platform)
	s.devicesOff = nil
	if link.Platform == Jitsi {
		s.url = func(l, name string) string {
			return strings.Replace(jitsiURL(l, name), "startWithAudioMuted=true", "startWithAudioMuted=false", 1)
		}
	}
	b, err := webpage.Launch(ctx, webpage.Options{
		Executable: program, Lang: s.lang, Binding: bindingName, Script: pageScript(`{"devices":true}`),
		Allow: func(u string) bool { return allowedPage(link, u) },
		// The sandbox of the audio service would not let it read the file; only this test guest runs without it.
		Args: []string{
			"--use-fake-device-for-media-stream", "--use-fake-ui-for-media-stream", "--use-file-for-fake-audio-capture=" + wav,
			"--disable-features=AudioServiceSandbox",
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(b.Close)
	// Meeting browsers are refused the microphone; this test guest speaks into one.
	grant := map[string]any{"permission": map[string]any{"name": "microphone"}, "setting": "granted"}
	if err := b.Call(ctx, "", "Browser.setPermission", grant, nil); err != nil {
		t.Fatal(err)
	}
	return b, newPageMeeting(b, link, s)
}

func TestLiveJitsi(t *testing.T) {
	tools, media := liveTools(t)
	wav := filepath.Join(*liveDir, "speaker.wav")
	speak(t, media, "ru", wav, "Коллеги, давайте начнём обсуждение релиза.", "Отчёт нужно подготовить до пятницы.",
		"Проверку стенда берёт на себя Анна.", "Следующая встреча во вторник утром.")
	random := make([]byte, 8)
	_, _ = rand.Read(random)
	link, err := ParseLink("https://meet.ffmuc.net/breans-check-" + hex.EncodeToString(random))
	if err != nil {
		t.Fatal(err)
	}
	ctx, done := context.WithTimeout(context.Background(), 5*time.Minute)
	defer done()
	sb, speaker := speakerBrowser(ctx, t, tools, link, wav)
	if err := speaker.Join(ctx, "Speaker Anna", func(p Phase) { t.Log("speaker", p) }); err != nil {
		keepShot(t, sb, "jitsi-speaker")
		t.Fatal(err)
	}
	t.Log("speaker is in", link)
	_, _ = speaker.ReadChat(ctx)

	sink := &logSink{t: t, inside: make(chan struct{})}
	control := make(chan Command, 1)
	result := make(chan error, 1)
	work := filepath.Join(*liveDir, "jitsi-meeting")
	_ = os.RemoveAll(work)
	req := Request{Link: link, Name: "Notes bot", Tools: tools, Speech: liveRecognizer(t), WorkDir: work, Control: control}
	if *liveAccount {
		if req.SignInTools, err = LocateSignIn(filepath.Join(*liveDir, "tools")); err != nil {
			t.Fatal(err)
		}
		req.ProfileDir = filepath.Join(*liveDir, "jitsi-profile")
		defer func() { _ = os.RemoveAll(req.ProfileDir) }()
	}
	go func() {
		result <- Run(ctx, req, sink)
	}()
	select {
	case <-sink.inside:
	case err := <-result:
		t.Fatal("the bot did not get in:", err)
	}
	var mic string
	time.Sleep(35 * time.Second)
	heard, err := speaker.ReadChat(ctx)
	t.Logf("the other guest reads %+v %v", heard, err)
	_ = sb.Eval(ctx, sb.PageSession(), "JSON.stringify(APP.conference._room.getParticipants().map(p => [p.getDisplayName(), p.getTracks().map(t => [t.getType(), t.isMuted()])]))", &mic)
	t.Log("the other guest sees", mic)
	keepShot(t, sb, "jitsi-speaker-in")
	control <- Command{Say: "Проверка связи"}
	time.Sleep(3 * time.Second)
	heard, _ = speaker.ReadChat(ctx)
	t.Logf("the other guest reads %+v", heard)
	if err := speaker.SendChat(ctx, "стоп конспект"); err != nil {
		t.Error(err)
	}
	select {
	case err := <-result:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(90 * time.Second):
		t.Fatal("the bot did not stop")
	}
	last := sink.states[len(sink.states)-1]
	if last.Reason != ReasonStopPhrase || len(sink.said) == 0 {
		t.Errorf("ended %s with %d utterances", last.Reason, len(sink.said))
	}
}

// TestLiveSpeaker is the other side of a check with a whole agent: a guest of the Jitsi room -live.url who speaks for -live.wait,
// writes down the chat, and leaves.
func TestLiveSpeaker(t *testing.T) {
	tools, media := liveTools(t)
	if *liveURL == "" {
		t.Skip("-live.url")
	}
	wav := filepath.Join(*liveDir, "speaker.wav")
	speak(t, media, "ru", wav, "Коллеги, давайте начнём обсуждение релиза.", "Решили выпускать версию в пятницу.",
		"Отчёт о проверке стенда готовит Анна до четверга.", "Остался вопрос, кто пишет новость для клиентов.")
	link, err := ParseLink(*liveURL)
	if err != nil {
		t.Fatal(err)
	}
	ctx, done := context.WithTimeout(context.Background(), *liveWait+2*time.Minute)
	defer done()
	b, speaker := speakerBrowser(ctx, t, tools, link, wav)
	if err := speaker.Join(ctx, "Анна Смирнова", func(p Phase) { t.Log("speaker", p) }); err != nil {
		keepShot(t, b, "speaker")
		t.Fatal(err)
	}
	for end := time.Now().Add(*liveWait); time.Now().Before(end); time.Sleep(5 * time.Second) {
		heard, err := speaker.ReadChat(ctx)
		if err != nil {
			t.Log(err)
		}
		for _, m := range heard {
			t.Logf("chat [%s] %s", m.Sender, m.Text)
		}
	}
	keepShot(t, b, "speaker")
}

// TestLiveLook opens one meeting link the way the bot does and says what it sees, without entering.
func TestLiveLook(t *testing.T) {
	tools, _ := liveTools(t)
	if *liveURL == "" {
		t.Skip("-live.url")
	}
	program, err := tools.Browser()
	if err != nil {
		t.Fatal(err)
	}
	ctx, done := context.WithTimeout(context.Background(), 3*time.Minute)
	defer done()
	b, err := webpage.Launch(ctx, webpage.Options{
		Executable: program, Lang: "en-US", Binding: bindingName, Script: pageScript("{}"),
		Allow: func(u string) bool {
			t.Log("navigate", strings.FieldsFunc(u, func(r rune) bool { return r == '?' || r == '#' })[0])
			return true
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	if err := b.Navigate(ctx, *liveURL); err != nil {
		t.Log(err)
	}
	look := func() {
		var seen string
		const script = `JSON.stringify({url: location.host + location.pathname, ua: navigator.userAgent,
			text: (document.body ? document.body.innerText : '').replace(/\s+/g, ' ').slice(0, 700),
			controls: [...document.querySelectorAll('button,input,a[role=button]')].filter((e) => e.getClientRects().length)
				.map((e) => e.tagName + ':' + (e.id ? '#' + e.id : '') + ':' + (e.innerText || e.getAttribute('aria-label') || e.placeholder || '').slice(0, 40)).slice(0, 30),
			frames: [...document.querySelectorAll('iframe')].map((f) => (f.src || '').split('?')[0].slice(0, 100))})`
		if err := b.Eval(ctx, b.PageSession(), script, &seen); err != nil {
			t.Log(err)
		}
		t.Log(seen)
	}
	time.Sleep(*liveWait)
	look()
	keepShot(t, b, "look-0")
	if *liveDo != "" {
		s, _ := specFor(Zoom)
		m := newPageMeeting(b, Link{Platform: Zoom}, s)
		for i, pattern := range strings.Split(*liveDo, ";") {
			sign := button(pattern)
			if selector, ok := strings.CutPrefix(pattern, "css:"); ok {
				sign = css(selector)
			}
			t.Log("press", pattern, m.click(ctx, []rule{sign}))
			time.Sleep(*liveWait)
			look()
			keepShot(t, b, "look-"+string(rune('1'+i)))
		}
	}
}

// TestLivePlatforms runs the bot against links that open no meeting, and records how far it gets.
func TestLivePlatforms(t *testing.T) {
	tools, _ := liveTools(t)
	links := map[string]string{
		"telemost": "https://telemost.yandex.ru/j/00000000000001",
		"meet":     "https://meet.google.com/abc-defg-hij",
		"teams":    "https://teams.live.com/meet/9300000000000?p=none",
		"zoom":     "https://zoom.us/j/10000000001",
		"jitsi":    "https://meet.jit.si/breans-check-nobody-here",
	}
	if *liveURL != "" {
		links = map[string]string{"given": *liveURL}
	}
	for name, raw := range links {
		t.Run(name, func(t *testing.T) {
			link, err := ParseLink(raw)
			if err != nil {
				t.Fatal(err)
			}
			ctx, done := context.WithTimeout(context.Background(), 4*time.Minute)
			defer done()
			sink := &logSink{t: t, inside: make(chan struct{})}
			work := filepath.Join(*liveDir, "platform-"+name)
			_ = os.RemoveAll(work)
			start := time.Now()
			control := make(chan Command, 2)
			go func() {
				select {
				case <-sink.inside:
					time.Sleep(10 * time.Second)
					control <- Command{Say: "Проверка связи"}
				case <-ctx.Done():
				}
			}()
			err = Run(ctx, Request{
				Link: link, Name: "Notes bot", Tools: tools, Speech: liveRecognizer(t), WorkDir: work, Control: control,
				WaitingRoomLimit: 40 * time.Second, MaxDuration: 45 * time.Second,
			}, sink)
			var r *Refusal
			if errors.As(err, &r) {
				t.Logf("refused after %s: %s: %s", time.Since(start).Round(time.Second), r.Reason, r.Detail)
				return
			}
			b, _ := json.Marshal(sink.states)
			t.Log(err, string(b))
		})
	}
}
