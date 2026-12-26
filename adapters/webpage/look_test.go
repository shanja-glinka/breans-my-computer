package webpage

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/platform/netguard"
)

// TestOnlyTheNamedLoopbackPortIsOpen checks the address of the connection itself, which is what a redirect, a frame, a script or a
// name with a new answer ends in.
func TestOnlyTheNamedLoopbackPortIsOpen(t *testing.T) {
	outside, own := &proxy{}, &proxy{localPort: 3000}
	for address, want := range map[string][2]bool{
		"93.184.216.34:443":       {true, true},
		"127.0.0.1:3000":          {false, true},
		"[::1]:3000":              {false, true},
		"[::ffff:127.0.0.1]:3000": {false, true},
		"127.0.0.1:3001":          {false, false},
		"192.168.1.1:3000":        {false, false},
		"10.0.0.1:80":             {false, false},
		"169.254.169.254:80":      {false, false},
		"100.64.0.1:443":          {false, false},
		"[fd00::1]:3000":          {false, false},
		"0.0.0.0:3000":            {false, false},
		"localhost:3000":          {false, false}, // a name is never a connected address
	} {
		if got := [2]bool{outside.control("", address, nil) == nil, own.control("", address, nil) == nil}; got != want {
			t.Errorf("%s: %v, want %v", address, got, want)
		}
	}
}

func TestTheProxyRefusesNamesOfTheComputerItself(t *testing.T) {
	var hits atomic.Int32
	inner := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { hits.Add(1) }))
	defer inner.Close()
	p, err := startProxy(0)
	if err != nil {
		t.Fatal(err)
	}
	defer p.close()
	through, _ := url.Parse("http://" + p.listener.Addr().String())
	client := &http.Client{Transport: &http.Transport{Proxy: http.ProxyURL(through)}, Timeout: 10 * time.Second}
	_, port, _ := net.SplitHostPort(inner.Listener.Addr().String())
	for _, target := range []string{"http://localhost:" + port, "http://127.0.0.1:" + port, "https://localhost:" + port} {
		req, _ := http.NewRequest(http.MethodGet, target, http.NoBody)
		if res, err := client.Do(req); err == nil {
			_ = res.Body.Close()
			t.Errorf("%s answered %s", target, res.Status)
		}
	}
	if hits.Load() != 0 || !errors.Is(p.failure("localhost"), netguard.ErrRefused) {
		t.Errorf("%d requests came through, %v", hits.Load(), p.failure("localhost"))
	}
}

func codeOf(err error) string {
	if e, ok := errors.AsType[*Error](err); ok && e.Cause != "" && e.Action != "" {
		return e.Code
	}
	return fmt.Sprint(err)
}

func TestALookTakesOnlyWebAddresses(t *testing.T) {
	for _, raw := range []string{"file:///etc/hosts", "ftp://example.com/", "javascript:alert(1)", "example.com", "https://user:pass@example.com/", "https:///x", "chrome://version", "data:text/html,x"} {
		if _, err := Look(context.Background(), Request{URL: raw}); codeOf(err) != CodeAddress {
			t.Errorf("%s: %v", raw, err)
		}
	}
	for _, raw := range []string{"http://127.0.0.1:1/", "http://localhost/", "http://[::1]:3000/", "http://127.9.9.9/"} {
		u, _ := url.Parse(raw)
		if _, err := localPort(u, false); codeOf(err) != CodeAddress {
			t.Errorf("%s: %v", raw, err)
		}
		if port, err := localPort(u, true); err != nil || port == 0 {
			t.Errorf("%s of the caller's own project: %d %v", raw, port, err)
		}
	}
}

func testLook(t *testing.T, r Request) (Result, error) {
	t.Helper()
	program := testProgram(t)
	u, err := checkRequest(r)
	if err != nil {
		return Result{}, err
	}
	ctx, done := context.WithTimeout(context.Background(), time.Minute)
	defer done()
	return lookWith(ctx, program, u, r)
}

// TestAPageReachesNothingInsideTheComputer opens the caller's own page and lets it try every way to another port of the computer.
func TestAPageReachesNothingInsideTheComputer(t *testing.T) {
	testProgram(t)
	var hits atomic.Int32
	secret := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		w.Header().Set("Access-Control-Allow-Origin", "*")
		_, _ = w.Write([]byte("secret of the computer"))
	}))
	defer secret.Close()
	udp, err := (&net.ListenConfig{}).ListenPacket(context.Background(), "udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = udp.Close() }()
	var packets atomic.Int32
	go func() {
		for b := make([]byte, 2048); ; {
			if _, _, err := udp.ReadFrom(b); err != nil {
				return
			}
			packets.Add(1)
		}
	}()
	inner := secret.URL
	own := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/away":
			http.Redirect(w, r, inner+"/redirected", http.StatusFound)
		default:
			_, _ = fmt.Fprintf(w, `<!doctype html><title>own</title><p id=out>waiting</p><img src="%[1]s/img"><img src="/away"><script src="%[1]s/script"></script>
<iframe src="%[1]s/frame"></iframe><iframe src="/away"></iframe><link rel=stylesheet href="%[1]s/css"><link rel=preconnect href="%[1]s">
<a id=leave href="/away">leave</a>
<script>
new WebSocket(%[2]q); navigator.sendBeacon(%[1]q + "/beacon", "x"); window.open(%[1]q + "/popup");
const pc = new RTCPeerConnection({iceServers: [{urls: "stun:%[3]s"}, {urls: "turn:%[4]s?transport=tcp", username: "u", credential: "p"}]});
pc.createDataChannel("x"); pc.createOffer().then((o) => pc.setLocalDescription(o));
Promise.allSettled([fetch(%[1]q + "/fetch"), fetch("/away")]).then((r) => { out.textContent = r.map((x) => x.status).join(" "); });
</script>`, inner, "ws"+strings.TrimPrefix(inner, "http")+"/ws", udp.LocalAddr(), strings.TrimPrefix(inner, "http://"))
		}
	}))
	defer own.Close()

	got, err := testLook(t, Request{URL: own.URL + "/", AllowLocal: true, Steps: []Step{{Do: "expect", Target: "#out", Value: "rejected rejected"}, {Do: "wait", Value: "1500"}, {Do: "click", Target: "leave"}}})
	if err != nil {
		t.Fatal(err)
	}
	if got.Title != "" && len(got.Steps) != 3 || !got.Steps[0].OK || got.Steps[2].OK || !strings.Contains(got.Steps[2].Note, "внутреннюю сеть") {
		t.Errorf("%+v", got)
	}
	if _, err := testLook(t, Request{URL: own.URL + "/away", AllowLocal: true}); codeOf(err) != CodeAddress {
		t.Errorf("a redirect inside: %v", err)
	}
	if _, err := testLook(t, Request{URL: own.URL + "/"}); codeOf(err) != CodeAddress {
		t.Errorf("a local page without the word of the caller: %v", err)
	}
	if hits.Load() != 0 || packets.Load() != 0 {
		t.Errorf("%d requests and %d packets reached another port of the computer", hits.Load(), packets.Load())
	}
}

const cart = `<!doctype html><meta charset=utf-8><title>Корзина</title><h1>Корзина</h1><div id=items><p>Чайник — 2 990 ₽</p><p>Ложка — 90 ₽</p></div>
<label>Промокод <input name=code></label><label><input type=checkbox id=gift> Подарок</label>
<select aria-label="Доставка"><option>Курьер</option><option value=p>Пункт выдачи</option></select>
<button onclick="if (confirm('Очистить?')) items.innerHTML = '<p>Корзина пуста</p>'">Очистить корзину</button><button disabled>Оплатить</button>
<p id=echo></p><script>
document.querySelector("[name=code]").addEventListener("keydown", (e) => { if (e.key === "Enter") echo.textContent = "код " + e.target.value + " " + gift.checked + " " + document.querySelector("select").value; });
console.error("первая", 7); setTimeout(() => { throw new Error("вторая"); }, 0);
</script>`

// TestAQuestionCanBeDeclinedAndThePageReloaded: without both an acceptor hands the last check back to a person (IMPL-121).
func TestAQuestionCanBeDeclinedAndThePageReloaded(t *testing.T) {
	own := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte(`<!doctype html><meta charset=utf-8><p id=items></p><button onclick="if (confirm('Очистить?')) { localStorage.empty = 1; show(); }">Очистить</button>
<script>const show = () => { items.textContent = localStorage.empty ? "Корзина пуста" : "Чайник"; }; show();</script>`))
	}))
	defer own.Close()
	got, err := testLook(t, Request{URL: own.URL, AllowLocal: true, Steps: []Step{
		{Do: "cancel", Target: "Очистить"},
		{Do: "expect", Target: "Чайник"},
		{Do: "click", Target: "Очистить"},
		{Do: "expect", Target: "Корзина пуста"},
		{Do: "reload"},
		{Do: "expect", Target: "Корзина пуста"},
		{Do: "expect", Target: "!Чайник"},
	}})
	if err != nil {
		t.Fatal(err)
	}
	for i, s := range got.Steps {
		if !s.OK {
			t.Errorf("step %d: %s", i+1, s.Note)
		}
	}
	if !strings.Contains(got.Steps[0].Note, "Отмена") || !strings.Contains(got.Steps[2].Note, "ОК") {
		t.Errorf("answers: %q, %q", got.Steps[0].Note, got.Steps[2].Note)
	}
}

func TestStepsDoWhatAPersonDoes(t *testing.T) {
	own := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte(cart))
	}))
	defer own.Close()
	shot := filepath.Join(t.TempDir(), "page.png")
	got, err := testLook(t, Request{URL: own.URL, AllowLocal: true, Width: 390, Height: 700, Screenshot: shot, Steps: []Step{
		{Do: "expect", Target: "Чайник", Value: "2 990"},
		{Do: "fill", Target: "Промокод", Value: "ЛЕТО"},
		{Do: "fill", Target: "Подарок", Value: "true"},
		{Do: "fill", Target: "Доставка", Value: "Пункт выдачи"},
		{Do: "press", Target: "Промокод", Value: "Enter"},
		{Do: "expect", Target: "#echo", Value: "код ЛЕТО true p"},
		{Do: "expect", Target: "Доставка", Value: "Самолёт"},
		{Do: "click", Target: "Очистить корзину"},
		{Do: "wait", Target: "Корзина пуста"},
		{Do: "expect", Target: "!Чайник"},
		{Do: "click", Target: "Оплатить"},
		{Do: "expect", Target: "Корзина"},
	}})
	if err != nil {
		t.Fatal(err)
	}
	var ok []string
	for _, s := range got.Steps {
		ok = append(ok, map[bool]string{true: "+", false: "-"}[s.OK])
	}
	if strings.Join(ok, "") != "++++++-+++--" || !strings.Contains(got.Steps[7].Note, "Очистить?") || !strings.Contains(got.Steps[10].Note, "выключен") {
		t.Errorf("steps %v: %+v", ok, got.Steps)
	}
	if got.Title != "Корзина" || !strings.Contains(got.Text, "Корзина пуста") || strings.Contains(got.Text, "Чайник") || got.FinalURL != own.URL+"/" {
		t.Errorf("%+v", got)
	}
	if c := strings.Join(got.Console, "|"); !strings.Contains(c, "первая 7") || !strings.Contains(c, "вторая") {
		t.Errorf("console %q", c)
	}
	if png, err := os.ReadFile(shot); err != nil || !strings.HasPrefix(string(png), "\x89PNG") {
		t.Errorf("the picture: %d bytes, %v", len(png), err)
	}
}

func TestLookMeasuresTheFinalPageAtPhoneWidth(t *testing.T) {
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte(`<!doctype html><title>Prices</title><body style="margin:0"><button onclick="this.hidden=true;document.querySelector('div').hidden=false">Prices</button><div hidden id="prices" style="width:505px">Total</div></body>`))
	}))
	defer site.Close()
	got, err := testLook(t, Request{URL: site.URL, AllowLocal: true, Width: 390, Height: 800, Capture: true, Steps: []Step{{Do: "click", Target: "Prices"}, {Do: "expect", Target: "Total"}}})
	if err != nil {
		t.Fatal(err)
	}
	if got.WindowWidth != 390 || got.ScrollWidth != 505 || got.OverflowElement != "div#prices" || len(got.Steps) != 2 || !got.Steps[1].OK || !strings.HasPrefix(string(got.PNG), "\x89PNG") {
		t.Fatalf("width=%d/%d element=%q steps=%+v image=%d", got.WindowWidth, got.ScrollWidth, got.OverflowElement, got.Steps, len(got.PNG))
	}
}
