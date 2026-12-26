package webpage

import (
	"cmp"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/shanja-glinka/agent-threads/services/main/internal/platform/netguard"
)

// The bounds of one look.
const (
	maxURLBytes     = 4 << 10
	maxSteps        = 50
	maxConsole      = 40
	maxConsoleRunes = 500
	lookLimit       = 3 * time.Minute  // of a caller without a deadline of its own
	loadLimit       = 15 * time.Second // waiting for a page to come to rest
	stepRest        = 5 * time.Second  // the same after a click or a key
)

// Codes of an [Error].
const (
	CodeAddress    = "address"     // the address is not one a look may open
	CodeNotOpened  = "not_opened"  // the page did not open
	CodeInstalling = "installing"  // the browser is not on the computer yet
	CodeBrowser    = "browser"     // the browser cannot work on this computer
	CodeScreenshot = "screenshot"  // the picture could not be written
	CodeRequest    = "bad_request" // the request itself is wrong
)

// Error is why a look did not happen: the cause and what a person can do about it, both in Russian.
type Error struct {
	Code   string
	Cause  string
	Action string
	Err    error
}

func (e *Error) Error() string { return e.Cause + ". " + e.Action }

// Unwrap returns the error under e.
func (e *Error) Unwrap() error { return e.Err }

//go:embed act.js
var actScript string

// Root is the directory of the browser for the running program; "" when the computer has no home directory for it.
func Root() string {
	programHome := ""
	if exe, err := os.Executable(); err == nil {
		if exe, err = filepath.EvalSymlinks(exe); err == nil {
			// <program home>/versions/<version>/<program>
			if versions := filepath.Dir(filepath.Dir(exe)); filepath.Base(versions) == "versions" {
				programHome = filepath.Dir(versions)
			}
		}
	}
	home := ""
	if u, err := user.Current(); err == nil && filepath.IsAbs(u.HomeDir) {
		home = u.HomeDir
	}
	root, _ := ToolsRoot(programHome, home)
	return root
}

func look(ctx context.Context, r Request) (Result, error) {
	target, err := checkRequest(r)
	if err != nil {
		return Result{}, err
	}
	program, err := ready(ctx, Root(), Client())
	if err != nil {
		return Result{}, err
	}
	return lookWith(ctx, program, target, r)
}

func checkRequest(r Request) (*url.URL, error) {
	bad := func(cause string) error {
		return &Error{Code: CodeRequest, Cause: cause, Action: "Исправьте вызов и повторите"}
	}
	u, err := url.Parse(strings.TrimSpace(r.URL))
	switch {
	case err != nil || len(r.URL) > maxURLBytes || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" || u.User != nil:
		return nil, &Error{Code: CodeAddress, Cause: "это не адрес страницы", Action: "Нужен полный адрес, который начинается с https:// или http://, без имени и пароля в нём"}
	case len(r.Steps) > maxSteps:
		return nil, bad("шагов больше " + strconv.Itoa(maxSteps))
	case r.Screenshot != "" && !filepath.IsAbs(r.Screenshot), r.Cover != "" && !filepath.IsAbs(r.Cover):
		return nil, bad("путь снимка не полный")
	case r.Width < 0 || r.Width > 4000 || r.Height < 0 || r.Height > 4000:
		return nil, bad("размер окна больше 4000 точек")
	}
	return u, nil
}

// ready returns the checked browser under root and installs it when it is missing. An installation that does not fit into ctx is
// continued by the next call.
func ready(ctx context.Context, root string, client *http.Client) (string, error) {
	if root == "" {
		return "", &Error{Code: CodeBrowser, Cause: "домашняя папка пользователя неизвестна, браузеру негде лежать", Action: "Запустите «Мой компьютер» от обычного пользователя"}
	}
	if _, ok := Pins(Target()); !ok {
		return "", &Error{Code: CodeBrowser, Cause: "для этой системы нет закреплённого браузера", Action: "Откройте страницу на компьютере с macOS или Linux"}
	}
	tools, err := Ensure(ctx, root, client, nil)
	if err != nil {
		return "", installError(ctx, root, err)
	}
	program, err := tools.Browser()
	if err != nil {
		return "", &Error{Code: CodeBrowser, Cause: "установленный браузер не совпадает с закреплённым и не запускается", Action: "Удалите папку " + tools.Dir + " и повторите: браузер установится заново", Err: err}
	}
	return program, nil
}

func installError(ctx context.Context, root string, err error) error {
	if full, ok := errors.AsType[*NoSpaceError](err); ok {
		return &Error{
			Code: CodeBrowser, Err: err, Cause: "на диске мало места для браузера: нужно " + strconv.FormatInt(full.Need>>20, 10) + " МБ, свободно " + strconv.FormatInt(full.Free>>20, 10) + " МБ",
			Action: "Освободите место и повторите",
		}
	}
	if errors.Is(err, syscall.ENOSPC) {
		return &Error{Code: CodeBrowser, Cause: "на диске кончилось место для браузера", Action: "Освободите место и повторите", Err: err}
	}
	have, all := downloaded(root)
	part := ""
	if have > 0 {
		part = ": загружено " + strconv.FormatInt(have>>20, 10) + " из " + strconv.FormatInt(all>>20, 10) + " МБ"
	}
	if ctx.Err() != nil {
		return &Error{Code: CodeInstalling, Cause: "браузер для просмотра страниц ещё устанавливается, это нужно один раз" + part, Action: "Повторите через минуту: загрузка продолжится с того же места", Err: err}
	}
	return &Error{Code: CodeInstalling, Cause: "браузер для просмотра страниц не загрузился" + part, Action: "Проверьте интернет на компьютере и повторите: загрузка продолжится с того же места", Err: err}
}

// looker is one look in progress.
type looker struct {
	b     *Browser
	proxy *proxy

	mu      sync.Mutex
	console []string
	dialogs []string
	pending map[string]bool // the requests of the page that have not ended
	asked   string          // the last top-level address asked for
	decline bool            // the step answers the questions of the page with Cancel
}

func lookWith(ctx context.Context, program string, target *url.URL, r Request) (Result, error) {
	if _, ok := ctx.Deadline(); !ok {
		var done context.CancelFunc
		ctx, done = context.WithTimeout(ctx, lookLimit)
		defer done()
	}
	local, err := localPort(target, r.AllowLocal)
	if err != nil {
		return Result{}, err
	}
	p, err := startProxy(local)
	if err != nil {
		return Result{}, &Error{Code: CodeBrowser, Cause: "браузеру не удалось открыть сеть", Action: "Повторите позже", Err: err}
	}
	defer p.close()
	l := &looker{proxy: p, pending: map[string]bool{}, asked: target.String()}
	said := &tail{max: 16 << 10}
	b, err := Launch(ctx, Options{
		Executable: program, Lang: "ru-RU", Width: r.Width, Height: r.Height, Args: p.args(), Stderr: said,
		Allow: func(raw string) bool {
			u, err := url.Parse(raw)
			return err == nil && (u.Scheme == "http" || u.Scheme == "https")
		},
		OnDialog: l.dialog, OnEvent: l.event,
	})
	if err != nil {
		return Result{}, launchError(ctx, said.String(), err)
	}
	defer b.Close()
	l.mu.Lock()
	l.b = b // the events of the browser come on their own goroutine
	l.mu.Unlock()
	if err := l.prepare(ctx); err != nil {
		return Result{}, launchError(ctx, said.String(), err)
	}
	if r.Width != 0 || r.Height != 0 {
		metrics := map[string]any{"width": cmp.Or(r.Width, 1280), "height": cmp.Or(r.Height, 800), "deviceScaleFactor": 1, "mobile": false}
		if err := b.Call(ctx, b.PageSession(), "Emulation.setDeviceMetricsOverride", metrics, nil); err != nil {
			return Result{}, launchError(ctx, said.String(), err)
		}
	}
	if err := l.b.Navigate(ctx, target.String()); err != nil {
		return Result{}, l.notOpened(ctx, err)
	}
	l.rest(ctx, loadLimit)
	if r.Cover != "" {
		if _, err := l.picture(ctx, r.Cover); err != nil {
			return Result{}, err
		}
	}
	out := Result{Steps: l.steps(ctx, r.Steps)}
	var page struct {
		Title, Text, URL, OverflowElement string
		WindowWidth, ScrollWidth          int
	}
	if err := l.b.Eval(ctx, l.b.PageSession(), `(() => {
		const width = window.innerWidth, scroll = document.documentElement.scrollWidth;
		let element = "";
		if (scroll > width) {
			const nodes = document.getElementsByTagName("*");
			let right = width;
			for (let i = 0; i < Math.min(5000, nodes.length); i++) {
				const e = nodes[i], edge = e.getBoundingClientRect().right + window.scrollX;
				if (edge <= right || edge > scroll + 1) continue;
				right = edge;
				element = e.localName + (e.id ? "#" + e.id : e.classList.length ? "." + e.classList[0] : "");
			}
		}
		return {Title: document.title, Text: (document.body?.innerText || "").slice(0, `+strconv.Itoa(MaxTextBytes)+`), URL: location.href,
			WindowWidth: width, ScrollWidth: scroll, OverflowElement: element.slice(0, 120)};
	})()`, &page); err != nil {
		return Result{}, l.notOpened(ctx, err)
	}
	out.Title, out.Text, out.FinalURL = cleanText(page.Title, 300), readable(page.Text), page.URL
	if dead(page.URL) {
		out.Text, out.FinalURL = "", l.lastAsked()
	}
	out.WindowWidth, out.ScrollWidth = page.WindowWidth, page.ScrollWidth
	out.OverflowElement = cleanText(page.OverflowElement, 120)
	if r.Screenshot != "" || r.Capture {
		png, err := l.picture(ctx, r.Screenshot)
		if err != nil {
			return Result{}, err
		}
		if r.Capture {
			out.PNG = png
		}
	}
	l.mu.Lock()
	out.Console = l.console
	l.mu.Unlock()
	return out, nil
}

// localPort is the loopback port a look may use: the one of its own address when the caller allowed it.
func localPort(u *url.URL, allow bool) (uint16, error) {
	host := strings.ToLower(u.Hostname())
	ip := net.ParseIP(host)
	if host != "localhost" && (ip == nil || !ip.IsLoopback()) {
		return 0, nil // the address is checked at the connection
	}
	if !allow {
		return 0, inside()
	}
	port, err := strconv.ParseUint(cmp.Or(u.Port(), map[string]string{"http": "80", "https": "443"}[u.Scheme]), 10, 16)
	if err != nil {
		return 0, &Error{Code: CodeAddress, Cause: "в адресе неверный порт", Action: "Исправьте адрес и повторите"}
	}
	return uint16(port), nil
}

func inside() error {
	return &Error{
		Code: CodeAddress, Err: netguard.ErrRefused, Cause: "адрес ведёт в сам компьютер или во внутреннюю сеть, такие страницы закрыты",
		Action: "Откройте её сами или назовите адрес в интернете",
	}
}

func launchError(ctx context.Context, said string, err error) error {
	if ctx.Err() != nil {
		return &Error{Code: CodeBrowser, Cause: "браузер не успел запуститься", Action: "Повторите: компьютер мог быть занят", Err: err}
	}
	failed := HostFailure("the browser", said, err)
	action := "Проверьте браузер в терминале компьютера: breans workcore meeting doctor"
	if host, ok := errors.AsType[*HostError](failed); ok && host.Install() != "" {
		action = "Выполните в терминале компьютера: " + host.Install()
	}
	return &Error{Code: CodeBrowser, Cause: "браузер не запустился на этом компьютере (" + cleanText(failed.Error(), 300) + ")", Action: action, Err: err}
}

func (l *looker) prepare(ctx context.Context) error {
	for _, name := range []string{"geolocation", "notifications", "clipboard-read"} {
		deny := map[string]any{"permission": map[string]any{"name": name}, "setting": "denied"}
		if err := l.b.Call(ctx, "", "Browser.setPermission", deny, nil); err != nil {
			return err
		}
	}
	for _, domain := range []string{"Log.enable", "Network.enable"} {
		if err := l.b.Call(ctx, l.b.PageSession(), domain, nil, nil); err != nil {
			return err
		}
	}
	return nil
}

// notOpened explains a page that did not open.
func (l *looker) notOpened(ctx context.Context, err error) error {
	host := hostOf(l.lastAsked())
	why := l.proxy.failure(host)
	dns, _ := errors.AsType[*net.DNSError](why)
	out := &Error{Code: CodeNotOpened, Cause: "страница " + host + " не открылась", Action: "Проверьте адрес и повторите", Err: err}
	switch {
	case errors.Is(why, netguard.ErrRefused):
		return inside()
	case dns != nil && dns.IsNotFound:
		out.Cause = "сайта " + host + " нет: имя не найдено"
	case dns != nil:
		out.Cause, out.Action = "компьютер не смог узнать адрес сайта "+host, "Проверьте интернет на компьютере и повторите"
	case errors.Is(why, syscall.ECONNREFUSED):
		out.Cause = "по адресу " + host + " никто не отвечает"
	case why != nil:
		out.Cause, out.Action = "сайт "+host+" не отвечает", "Проверьте интернет на компьютере и повторите позже"
	case ctx.Err() != nil:
		out.Cause, out.Action = "страница "+host+" не успела открыться", "Повторите позже"
	case strings.Contains(err.Error(), "ERR_ABORTED"):
		out.Cause, out.Action = "по этому адресу файл, а не страница", "Файлы просмотр не скачивает: назовите адрес страницы"
	case strings.Contains(err.Error(), "ERR_CERT"):
		out.Cause, out.Action = "у сайта "+host+" неверный сертификат, соединение не защищено", "Проверьте адрес"
	}
	return out
}

func (l *looker) lastAsked() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.asked
}

// dead reports the page the browser shows in place of one that did not open.
func dead(address string) bool { return strings.HasPrefix(address, "chrome-error:") }

func (l *looker) dialog(text string) (accept bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.dialogs) < 5 {
		l.dialogs = append(l.dialogs, cleanText(text, 200))
	}
	return !l.decline
}

func (l *looker) note(line string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if line = cleanText(line, maxConsoleRunes); line != "" && len(l.console) < maxConsole {
		l.console = append(l.console, line)
	}
}

type remoteValue struct {
	Value       json.RawMessage `json:"value"`
	Description string          `json:"description"`
}

func (v remoteValue) String() string {
	var s string
	if json.Unmarshal(v.Value, &s) == nil && len(v.Value) > 0 {
		return s
	}
	return cmp.Or(v.Description, string(v.Value))
}

func (l *looker) event(e Event) {
	switch e.Method {
	case "Runtime.consoleAPICalled":
		var p struct {
			Type string        `json:"type"`
			Args []remoteValue `json:"args"`
		}
		if json.Unmarshal(e.Params, &p) == nil && (p.Type == "error" || p.Type == "assert") {
			words := make([]string, 0, len(p.Args))
			for _, a := range p.Args {
				words = append(words, a.String())
			}
			l.note(strings.Join(words, " "))
		}
	case "Runtime.exceptionThrown":
		var p struct {
			Details struct {
				Text      string       `json:"text"`
				Exception *remoteValue `json:"exception"`
			} `json:"exceptionDetails"`
		}
		if json.Unmarshal(e.Params, &p) == nil {
			line := p.Details.Text
			if p.Details.Exception != nil {
				line += " " + p.Details.Exception.String()
			}
			l.note(line)
		}
	case "Log.entryAdded":
		var p struct {
			Entry struct{ Level, Text, URL string } `json:"entry"`
		}
		if json.Unmarshal(e.Params, &p) == nil && p.Entry.Level == "error" {
			l.note(p.Entry.Text + " " + p.Entry.URL)
		}
	case "Network.requestWillBeSent":
		var p struct {
			ID      string `json:"requestId"`
			Type    string `json:"type"`
			Frame   string `json:"frameId"`
			Request struct {
				URL string `json:"url"`
			} `json:"request"`
		}
		if json.Unmarshal(e.Params, &p) != nil {
			return
		}
		l.mu.Lock()
		if p.Type != "EventSource" && p.Type != "Ping" {
			l.pending[p.ID] = true
		}
		if p.Type == "Document" && l.b != nil && p.Frame == l.b.mainFrame() {
			l.asked = p.Request.URL
		}
		l.mu.Unlock()
	case "Network.loadingFinished", "Network.loadingFailed":
		var p struct {
			ID string `json:"requestId"`
		}
		if json.Unmarshal(e.Params, &p) == nil {
			l.mu.Lock()
			delete(l.pending, p.ID)
			l.mu.Unlock()
		}
	}
}

// rest waits until the page has loaded, its requests have ended and its text no longer changes; a page that never stops asking is
// taken once its text has stood for three seconds.
func (l *looker) rest(ctx context.Context, limit time.Duration) {
	ctx, done := context.WithTimeout(ctx, limit)
	defer done()
	const tick = 200 * time.Millisecond
	last, still := -1, 0
	for {
		var page struct {
			Ready bool
			Size  int
		}
		if err := l.b.Eval(ctx, l.b.PageSession(), `({Ready: document.readyState === "complete", Size: (document.body?.innerText || "").length})`, &page); err != nil {
			page.Ready = false // between two documents
		}
		l.mu.Lock()
		quiet := len(l.pending) == 0
		l.mu.Unlock()
		if page.Ready && page.Size == last {
			still++
		} else {
			still = 0
		}
		last = page.Size
		if still >= 3 && quiet || still >= 15 {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(tick):
		}
	}
}

// picture captures the viewport and optionally writes a trimmed copy to a new file.
func (l *looker) picture(ctx context.Context, path string) ([]byte, error) {
	failed := func(err error) error {
		return &Error{Code: CodeScreenshot, Cause: "снимок страницы не сохранён", Action: "Повторите просмотр", Err: err}
	}
	png, err := l.b.Screenshot(ctx)
	if err != nil {
		return nil, failed(err)
	}
	if path == "" {
		return png, nil
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY|syscall.O_NOFOLLOW, 0o600) //nolint:gosec // the caller names a new file of its own
	if err != nil {
		return nil, failed(err)
	}
	_, err = f.Write(trimmed(png))
	if err = errors.Join(err, f.Close()); err != nil {
		_ = os.Remove(path)
		return nil, failed(err)
	}
	return png, nil
}

// readable drops the control characters and the empty lines of the text of a page and cuts it to [MaxTextBytes].
func readable(text string) string {
	var out strings.Builder
	for line := range strings.Lines(text) {
		line = strings.TrimSpace(strings.Map(func(r rune) rune {
			switch {
			case unicode.IsSpace(r):
				return ' '
			case unicode.IsControl(r), unicode.Is(unicode.Cf, r), r == utf8.RuneError:
				return -1
			}
			return r
		}, line))
		if line == "" {
			continue
		}
		if out.Len() > 0 {
			out.WriteByte('\n')
		}
		if room := MaxTextBytes - out.Len(); len(line) > room {
			for room > 0 && !utf8.RuneStart(line[room]) {
				room--
			}
			out.WriteString(line[:max(room, 0)])
			break
		}
		out.WriteString(line)
	}
	return out.String()
}
