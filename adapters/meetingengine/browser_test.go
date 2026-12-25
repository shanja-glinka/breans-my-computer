package meetingengine

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/speechengine"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/webpage"
)

var meetingTools = flag.String("meeting.tools", "", "root of an installed meeting toolset for the browser tests")

func testProgram(t *testing.T) string {
	t.Helper()
	root := *meetingTools
	if root == "" {
		home, _ := os.UserHomeDir()
		root, _ = ToolsRoot("", home)
	}
	tools, err := webpage.Locate(webpage.Beside(root))
	if err != nil {
		t.Skipf("no browser beside %q, it is not tested (Ensure installs it; or -meeting.tools)", root)
	}
	program, err := tools.Browser()
	if err != nil {
		t.Fatal(err)
	}
	return program
}

type received struct {
	mu   sync.Mutex
	msgs []string
}

func (r *received) add(s string) { r.mu.Lock(); r.msgs = append(r.msgs, s); r.mu.Unlock() }

func testBrowser(ctx context.Context, t *testing.T, origin string, got *received) *webpage.Browser {
	t.Helper()
	b, err := webpage.Launch(ctx, webpage.Options{
		Executable: testProgram(t), Lang: "en-US", Binding: bindingName, Script: pageScript(`{"telemost":false}`),
		Allow:     func(u string) bool { return strings.HasPrefix(u, origin+"/") },
		OnBinding: got.add,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(b.Close)
	return b
}

// A page that calls itself: two pairs of peer connections carry a tone each, and one pair a silent track too.
const callPage = `<!doctype html><body><script>
(async () => {
  const ctx = new AudioContext();
  const source = (level, hz) => {
    const o = ctx.createOscillator(), g = ctx.createGain(), d = ctx.createMediaStreamDestination();
    o.frequency.value = hz; g.gain.value = level; o.connect(g); g.connect(d); o.start();
    return d.stream.getAudioTracks()[0];
  };
  const call = async (tracks) => {
    const a = new RTCPeerConnection(), b = new RTCPeerConnection();
    a.onicecandidate = (e) => e.candidate && b.addIceCandidate(e.candidate);
    b.onicecandidate = (e) => e.candidate && a.addIceCandidate(e.candidate);
    for (const t of tracks) a.addTrack(t);
    await a.setLocalDescription(await a.createOffer());
    await b.setRemoteDescription(a.localDescription);
    await b.setLocalDescription(await b.createAnswer());
    await a.setRemoteDescription(b.localDescription);
  };
  await call([source(0.3, 440), source(0, 500)]);
  await call([source(0.3, 880)]);
  const mic = await navigator.mediaDevices.getUserMedia({ audio: true, video: true });
  window.__mic = mic.getTracks().map((t) => t.kind + ':' + t.enabled).join(',');
  window.__video = await navigator.mediaDevices.getUserMedia({ video: true }).then(() => 'open', (e) => e.name);
  window.__screen = await navigator.mediaDevices.getDisplayMedia().then(() => 'open', (e) => e.name);
  window.__grants = (await Promise.all(['microphone', 'camera'].map((name) => navigator.permissions.query({ name })))).map((p) => p.state).join(',');
})();
</script></body>`

func TestHookTakesIncomingSound(t *testing.T) {
	testProgram(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(callPage)) }))
	defer srv.Close()
	ctx, done := context.WithTimeout(context.Background(), time.Minute)
	defer done()
	got := &received{}
	b := testBrowser(ctx, t, srv.URL, got)
	if err := b.Navigate(ctx, srv.URL+"/"); err != nil {
		t.Fatal(err)
	}
	time.Sleep(4 * time.Second)
	var devices string
	if err := b.Eval(ctx, b.PageSession(), "window.__mic + ' ' + window.__video + ' ' + window.__screen + ' ' + window.__grants", &devices); err != nil {
		t.Fatal(err)
	}
	if devices != "audio:false NotAllowedError NotAllowedError denied,denied" {
		t.Errorf("devices of the page: %q", devices)
	}
	got.mu.Lock()
	defer got.mu.Unlock()
	samples := map[string]int{}
	for _, m := range got.msgs {
		var v struct{ Type, ID, PCM string }
		if err := json.Unmarshal([]byte(m), &v); err != nil || v.Type != "audio" {
			t.Fatalf("message %.80s", m)
		}
		raw, err := base64.StdEncoding.DecodeString(v.PCM)
		if err != nil {
			t.Fatal(err)
		}
		samples[v.ID] += len(raw) / 2
		peak := 0
		for _, s := range speechengine.DecodePCM(raw) {
			peak = max(peak, int(s), -int(s))
		}
		if peak > 20000 {
			t.Errorf("peak %d", peak)
		}
	}
	if len(samples) != 2 {
		t.Fatalf("%d tracks with sound, want the two tones and not the silent one: %v", len(samples), samples)
	}
	for id, n := range samples {
		// About 3 s of 16 kHz sound arrived in the 4 s.
		if n < 2*sampleRate || n > 5*sampleRate {
			t.Errorf("track %s: %d samples", id, n)
		}
	}
}

func TestPageStaysOnTheMeeting(t *testing.T) {
	testProgram(t)
	var mu sync.Mutex
	var asked []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		asked = append(asked, r.Host+r.URL.Path)
		mu.Unlock()
		other := strings.Replace("http://"+r.Host, "127.0.0.1", "localhost", 1)
		switch r.URL.Path {
		case "/":
			_, _ = fmt.Fprintf(w, `<script>window.open(%q); setTimeout(() => { location.href = %q }, 300)</script>`, other+"/popup", other+"/away")
		case "/redirect":
			http.Redirect(w, r, other+"/redirected", http.StatusFound)
		}
	}))
	defer srv.Close()
	ctx, done := context.WithTimeout(context.Background(), time.Minute)
	defer done()
	b := testBrowser(ctx, t, srv.URL, &received{})
	if err := b.Navigate(ctx, srv.URL+"/"); err != nil {
		t.Fatal(err)
	}
	time.Sleep(1500 * time.Millisecond)
	if b.BlockedHost() != "localhost" {
		t.Fatalf("blocked %q", b.BlockedHost())
	}
	_ = b.Navigate(ctx, srv.URL+"/redirect")
	time.Sleep(500 * time.Millisecond)
	mu.Lock()
	defer mu.Unlock()
	for _, a := range asked {
		if strings.HasSuffix(a, "/away") || strings.HasSuffix(a, "/redirected") {
			t.Errorf("the page left the meeting: %s", a)
		}
	}
	var targets struct {
		Infos []struct{ Type, URL string } `json:"targetInfos"`
	}
	if err := b.Call(ctx, "", "Target.getTargets", nil, &targets); err != nil {
		t.Fatal(err)
	}
	for _, info := range targets.Infos {
		if strings.Contains(info.URL, "/popup") {
			t.Error("the popup stayed open")
		}
	}
}

func fixtures() *httptest.Server {
	mux := http.NewServeMux()
	mux.Handle("/fixtures/", http.StripPrefix("/fixtures/", http.FileServer(http.Dir(filepath.Join("testdata", "fixtures")))))
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("<p>blank</p>")) })
	return httptest.NewServer(mux)
}

// fixtureMeeting is a pageMeeting of platform on a saved page.
func fixtureMeeting(t *testing.T, b *webpage.Browser, platform Platform, url string) *pageMeeting {
	t.Helper()
	s, ok := specFor(platform)
	if !ok {
		t.Fatal(platform)
	}
	s.url = func(link, _ string) string { return link }
	m := newPageMeeting(b, Link{Platform: platform, URL: url}, s)
	m.poll = 100 * time.Millisecond
	return m
}

// The files of testdata/fixtures are named <platform>-<what>-<phase>[-<reason>].html.
func TestPhasesOfSavedPages(t *testing.T) {
	testProgram(t)
	srv := fixtures()
	defer srv.Close()
	ctx, done := context.WithTimeout(context.Background(), 2*time.Minute)
	defer done()
	b := testBrowser(ctx, t, srv.URL, &received{})
	files, _ := filepath.Glob("testdata/fixtures/*.html")
	checked := 0
	for _, f := range files {
		parts := strings.Split(strings.TrimSuffix(filepath.Base(f), ".html"), "-")
		if len(parts) < 3 {
			continue
		}
		want, reason := Phase(parts[2]), Reason("")
		if len(parts) == 4 {
			reason = Reason(parts[3])
		}
		m := fixtureMeeting(t, b, Platform(parts[0]), srv.URL+"/fixtures/"+filepath.Base(f))
		if err := b.Navigate(ctx, m.link.URL); err != nil {
			t.Fatal(err)
		}
		time.Sleep(200 * time.Millisecond)
		l, err := m.observe(ctx)
		if err != nil {
			t.Fatal(f, err)
		}
		if got, why := decide(m.spec, l); got != want || why != reason {
			t.Errorf("%s: %s %s (%v)", filepath.Base(f), got, why, l.hits)
		}
		checked++
	}
	if checked < 25 {
		t.Fatalf("%d fixtures", checked)
	}
}

func TestJoinWaitsForTheNameAndTheChat(t *testing.T) {
	testProgram(t)
	srv := fixtures()
	defer srv.Close()
	ctx, done := context.WithTimeout(context.Background(), time.Minute)
	defer done()
	b := testBrowser(ctx, t, srv.URL, &received{})
	m := fixtureMeeting(t, b, Meet, srv.URL+"/fixtures/meet-flow.html")
	var phases []Phase
	if err := m.Join(ctx, "Notes bot", func(p Phase) { phases = append(phases, p) }); err != nil {
		t.Fatal(err, phases)
	}
	var name string
	_ = b.Eval(ctx, b.PageSession(), "window.__joinedAs", &name)
	if name != "Notes bot" {
		t.Fatalf("joined as %q", name)
	}
	if len(phases) < 2 || phases[0] != PhaseJoining || phases[1] != PhaseWaitingRoom {
		t.Fatalf("phases %v", phases)
	}
	// The panel is closed at first: nothing to read, then the send opens it.
	if got, err := m.ReadChat(ctx); err != nil || len(got) != 0 {
		t.Fatal(got, err)
	}
	if err := m.SendChat(ctx, "Веду конспект"); err != nil {
		t.Fatal(err)
	}
	if err := b.Eval(ctx, b.PageSession(), "window.__say('Анна', 'стоп\u0007 конспект')", nil); err != nil {
		t.Fatal(err)
	}
	got, err := m.ReadChat(ctx)
	if err != nil || len(got) != 2 || got[0].Text != "Веду конспект" || got[1].Sender != "Анна" || got[1].Text != "стоп конспект" {
		t.Fatalf("%+v %v", got, err)
	}
	if reason, ended, _ := m.Ended(ctx); ended {
		t.Fatal("ended in the meeting:", reason)
	}
	// An announcement counts only when the chat shows it.
	if err := m.Announce(ctx, "Веду конспект этой встречи"); err != nil {
		t.Fatal(err)
	}
	_ = b.Eval(ctx, b.PageSession(), "const t = document.querySelector('textarea'); t.replaceWith(t.cloneNode()); 1", nil)
	if err := m.Announce(ctx, "Веду конспект этой встречи"); !errors.Is(err, errNoChat) {
		t.Fatal("a message the chat never showed:", err)
	}
	_ = b.Eval(ctx, b.PageSession(), "document.body.innerHTML = 'You left the meeting'", nil)
	m.Ended(ctx) //nolint:errcheck // the second look decides
	if reason, ended, _ := m.Ended(ctx); !ended || reason != ReasonEnded {
		t.Fatal(reason, ended)
	}

	// Without a name field the bot would come in unnamed: it does not press join.
	m = fixtureMeeting(t, b, Meet, srv.URL+"/fixtures/meet-nameless.html")
	m.joinLimit = 2 * time.Second
	var r *Refusal
	if err := m.Join(ctx, "Notes bot", func(Phase) {}); !errors.As(err, &r) || r.Reason != ReasonLayoutChanged {
		t.Fatal(err)
	}
	var clicked bool
	_ = b.Eval(ctx, b.PageSession(), "!!window.__clicked", &clicked)
	if clicked {
		t.Fatal("join was pressed without the name")
	}

	// Under an account the service has the name: the button is pressed without a field.
	m = fixtureMeeting(t, b, Meet, srv.URL+"/fixtures/meet-nameless.html")
	m.account, m.joinLimit = true, 8*time.Second
	if err := m.Join(ctx, "Notes bot", func(Phase) {}); !errors.As(err, &r) || r.Reason != ReasonTimeout {
		t.Fatal(err)
	}
	_ = b.Eval(ctx, b.PageSession(), "!!window.__clicked", &clicked)
	if !clicked {
		t.Fatal("join was not pressed under an account")
	}
}
