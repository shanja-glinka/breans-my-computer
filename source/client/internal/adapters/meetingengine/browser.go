package meetingengine

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// bindingName is the function the page script calls to hand data to the engine.
const bindingName = "__breansMeeting"

// browserOptions describe one browser of one meeting.
type browserOptions struct {
	Executable string
	// ProfileDir is a profile to keep (a sign-in of the owner); empty makes an empty one and removes it on close.
	ProfileDir string
	// stderr takes what the browser says about itself; nil drops it.
	stderr io.Writer
	Lang   string
	// Script runs in every frame before the scripts of the page.
	Script string
	// Allow decides where the top-level document may go; a nil Allow refuses everything but about:blank.
	Allow func(url string) bool
	// OnBinding receives what the page script sends. It must not block.
	OnBinding func(payload string)
	// args are extra switches for tests.
	args []string
}

// browser is a running headless shell with one page.
type browser struct {
	opts    browserOptions
	cdp     *cdp
	cancel  context.CancelFunc
	exited  chan struct{}
	pid     int
	profile string
	remove  bool
	pipes   []io.Closer

	mu      sync.Mutex
	page    string // the session of the page
	target  string // the target (and main frame) of the page
	frames  map[string]bool
	blocked string // the host of a refused top-level navigation
	closing bool   // no new work starts

	work sync.WaitGroup // the handlers of events
}

// browserArgs are the switches of every meeting browser. None of them hides that a program drives it: the engine joins
// openly and neither disguises itself nor works around protection from robots.
func browserArgs(profile, lang string) []string {
	return []string{
		"--remote-debugging-pipe",
		"--user-data-dir=" + profile,
		"--no-first-run",
		"--no-default-browser-check",
		"--disable-background-networking",
		"--disable-background-timer-throttling",
		"--disable-renderer-backgrounding",
		"--disable-backgrounding-occluded-windows",
		"--disable-breakpad",
		"--disable-crash-reporter",
		"--disable-component-update",
		"--disable-default-apps",
		"--disable-extensions",
		"--disable-sync",
		"--password-store=basic",
		"--use-mock-keychain",
		"--mute-audio",
		"--autoplay-policy=no-user-gesture-required",
		"--window-size=1280,800",
		"--lang=" + lang,
		"--accept-lang=" + lang,
	}
}

// browserEnv is the whole environment of a browser: its home and temporary files are inside the profile.
func browserEnv(profile string) ([]string, error) {
	home := filepath.Join(profile, "home")
	tmp := filepath.Join(profile, "tmp")
	for _, dir := range []string{profile, home, tmp} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return nil, err
		}
	}
	return []string{
		"HOME=" + home, "TMPDIR=" + tmp, "LANG=en_US.UTF-8", "PATH=/usr/bin:/bin",
		"XDG_CONFIG_HOME=" + filepath.Join(home, "config"), "XDG_CACHE_HOME=" + filepath.Join(home, "cache"),
	}, nil
}

// launchBrowser starts the browser with the DevTools pipe and prepares its page. The browser and all its children die when
// ctx ends, when close is called, and (the pipe closing) when this process dies.
func launchBrowser(ctx context.Context, opts browserOptions) (b *browser, err error) {
	b = &browser{opts: opts, profile: opts.ProfileDir, frames: map[string]bool{}, exited: make(chan struct{})}
	if b.profile == "" {
		if b.profile, err = os.MkdirTemp("", "breans-meeting-profile-"); err != nil {
			return nil, err
		}
		b.remove = true
	}
	defer func() {
		if err != nil {
			b.close()
		}
	}()
	env, err := browserEnv(b.profile)
	if err != nil {
		return b, err
	}
	// The browser reads commands from descriptor 3 and writes to descriptor 4.
	cmdR, cmdW, err := os.Pipe()
	if err != nil {
		return b, err
	}
	outR, outW, err := os.Pipe()
	if err != nil {
		_ = cmdR.Close()
		_ = cmdW.Close()
		return b, err
	}
	b.pipes = []io.Closer{cmdW, outR}
	args := append(browserArgs(b.profile, opts.Lang), opts.args...)
	run, cancel := context.WithCancel(ctx)
	b.cancel = cancel
	cmd := groupCommand(run, opts.Executable, env, append(args, "about:blank")...)
	cmd.ExtraFiles = append(cmd.ExtraFiles, cmdR, outW)
	cmd.Stderr = opts.stderr
	if !b.remove {
		closeGently(cmd) // a kept profile has to be saved
	}
	err = cmd.Start()
	_ = cmdR.Close()
	_ = outW.Close()
	if err != nil {
		cancel()
		return b, fmt.Errorf("meetingengine: the browser did not start: %w", err)
	}
	b.pid = cmd.Process.Pid
	go func() {
		_ = cmd.Wait()
		_ = killGroup(cmd) // children that outlived the browser
		close(b.exited)
	}()
	b.cdp = newCDP(newPipeConn(outR, cmdW), b.handle)
	go func() {
		<-b.cdp.done // a browser that cannot be spoken to is ended
		cancel()
	}()
	start, done := context.WithTimeout(ctx, 30*time.Second)
	defer done()
	err = b.preparePage(start)
	return b, err
}

func (b *browser) preparePage(ctx context.Context) error {
	if err := b.cdp.call(ctx, "", "Browser.setDownloadBehavior", map[string]any{"behavior": "deny"}, nil); err != nil {
		return err
	}
	// The browser itself refuses every page the microphone and the camera, whatever the page script manages to replace.
	for _, name := range []string{"microphone", "camera"} {
		deny := map[string]any{"permission": map[string]any{"name": name}, "setting": "denied"}
		if err := b.cdp.call(ctx, "", "Browser.setPermission", deny, nil); err != nil {
			return &Refusal{Reason: ReasonBlocked, Detail: "the browser could not be forbidden to use the microphone and camera"}
		}
	}
	var created struct {
		ID string `json:"targetId"`
	}
	if err := b.cdp.call(ctx, "", "Target.createTarget", map[string]any{"url": "about:blank"}, &created); err != nil {
		return err
	}
	var attached struct {
		Session string `json:"sessionId"`
	}
	if err := b.cdp.call(ctx, "", "Target.attachToTarget", map[string]any{"targetId": created.ID, "flatten": true}, &attached); err != nil {
		return err
	}
	b.mu.Lock()
	b.page, b.target = attached.Session, created.ID
	b.mu.Unlock()
	if err := b.prepareFrame(ctx, attached.Session); err != nil {
		return err
	}
	if err := b.cdp.call(ctx, attached.Session, "Fetch.enable", map[string]any{
		"patterns": []map[string]any{{"urlPattern": "*", "resourceType": "Document"}},
	}, nil); err != nil {
		return err
	}
	// Pages a site opens by itself are closed: the meeting lives in the one guarded page.
	return b.cdp.call(ctx, "", "Target.setDiscoverTargets", map[string]any{"discover": true}, nil)
}

// prepareFrame installs the binding and the page script in the target of a session and holds its child frames until they
// have them too.
func (b *browser) prepareFrame(ctx context.Context, session string) error {
	steps := []struct {
		method string
		params any
	}{
		{"Runtime.enable", nil},
		{"Page.enable", nil},
		{"Runtime.addBinding", map[string]any{"name": bindingName}},
		{"Page.addScriptToEvaluateOnNewDocument", map[string]any{"source": b.opts.Script, "runImmediately": true}},
		{"Target.setAutoAttach", map[string]any{"autoAttach": true, "waitForDebuggerOnStart": true, "flatten": true}},
	}
	for _, s := range steps {
		if err := b.cdp.call(ctx, session, s.method, s.params, nil); err != nil {
			return err
		}
	}
	return nil
}

func (b *browser) handle(e cdpEvent) {
	switch e.Method {
	case "Runtime.bindingCalled":
		var p struct {
			Name    string `json:"name"`
			Payload string `json:"payload"`
		}
		if json.Unmarshal(e.Params, &p) == nil && p.Name == bindingName && b.opts.OnBinding != nil {
			b.opts.OnBinding(p.Payload)
		}
	case "Fetch.requestPaused":
		b.guard(e)
	case "Page.frameNavigated":
		var p struct {
			Frame struct {
				ID     string `json:"id"`
				Parent string `json:"parentId"`
				URL    string `json:"url"`
			} `json:"frame"`
		}
		if json.Unmarshal(e.Params, &p) != nil {
			return
		}
		b.mu.Lock()
		top := p.Frame.ID == b.target && p.Frame.Parent == ""
		b.mu.Unlock()
		// A navigation that reached the page without a request (served by a worker of the site) is caught here.
		if top && !b.allowed(p.Frame.URL) && p.Frame.URL != "chrome-error://chromewebdata/" {
			b.refuse(p.Frame.URL)
			b.spawn(func() { b.quietCall(e.Session, "Page.navigate", map[string]any{"url": "about:blank"}) })
		}
	case "Page.javascriptDialogOpening":
		b.spawn(func() { b.quietCall(e.Session, "Page.handleJavaScriptDialog", map[string]any{"accept": false}) })
	case "Target.attachedToTarget":
		b.attached(e.Params)
	case "Target.detachedFromTarget":
		var p struct {
			Session string `json:"sessionId"`
		}
		if json.Unmarshal(e.Params, &p) == nil {
			b.mu.Lock()
			delete(b.frames, p.Session)
			b.mu.Unlock()
		}
	case "Target.targetCreated":
		var p struct {
			Info struct {
				ID   string `json:"targetId"`
				Type string `json:"type"`
				URL  string `json:"url"`
			} `json:"targetInfo"`
		}
		if json.Unmarshal(e.Params, &p) != nil || p.Info.Type != "page" {
			return
		}
		b.mu.Lock()
		own := p.Info.ID == b.target
		b.mu.Unlock()
		// The blank page the browser starts with stays.
		if !own && p.Info.URL != "about:blank" {
			b.spawn(func() { b.quietCall("", "Target.closeTarget", map[string]any{"targetId": p.Info.ID}) })
		}
	}
}

// guard lets a document request pass unless it takes the top-level page outside the allowed ones.
func (b *browser) guard(e cdpEvent) {
	var p struct {
		ID      string `json:"requestId"`
		Frame   string `json:"frameId"`
		Request struct {
			URL string `json:"url"`
		} `json:"request"`
	}
	if json.Unmarshal(e.Params, &p) != nil {
		return
	}
	b.mu.Lock()
	top := p.Frame == b.target
	b.mu.Unlock()
	if top && !b.allowed(p.Request.URL) {
		b.refuse(p.Request.URL)
		b.spawn(func() {
			b.quietCall(e.Session, "Fetch.failRequest", map[string]any{"requestId": p.ID, "errorReason": "BlockedByClient"})
		})
		return
	}
	b.spawn(func() { b.quietCall(e.Session, "Fetch.continueRequest", map[string]any{"requestId": p.ID}) })
}

func (b *browser) allowed(url string) bool {
	return url == "about:blank" || (b.opts.Allow != nil && b.opts.Allow(url))
}

func (b *browser) refuse(raw string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.blocked = hostOf(raw)
}

// attached prepares a child target (a frame of another site, a popup, a worker) before it runs, then lets it go.
func (b *browser) attached(params json.RawMessage) {
	var p struct {
		Session string `json:"sessionId"`
		Waiting bool   `json:"waitingForDebugger"`
		Info    struct {
			Type string `json:"type"`
		} `json:"targetInfo"`
	}
	if json.Unmarshal(params, &p) != nil {
		return
	}
	b.mu.Lock()
	known := p.Session == b.page || b.page == ""
	b.mu.Unlock()
	if known {
		return
	}
	b.spawn(func() {
		if p.Info.Type == "iframe" {
			ctx, done := context.WithTimeout(context.Background(), 10*time.Second)
			defer done()
			if b.prepareFrame(ctx, p.Session) == nil {
				b.mu.Lock()
				b.frames[p.Session] = true
				b.mu.Unlock()
			}
		}
		if p.Waiting {
			b.quietCall(p.Session, "Runtime.runIfWaitingForDebugger", nil)
		}
	})
}

// spawn runs f unless the browser is closing; close waits for what was started.
func (b *browser) spawn(f func()) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.closing {
		b.work.Go(f)
	}
}

func (b *browser) quietCall(session, method string, params any) {
	ctx, done := context.WithTimeout(context.Background(), 10*time.Second)
	defer done()
	_ = b.cdp.call(ctx, session, method, params, nil) // the target may be gone by now
}

func (b *browser) pageSession() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.page
}

// sessions are the page and its frames of other sites.
func (b *browser) sessions() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	out := []string{b.page}
	for s := range b.frames {
		out = append(out, s)
	}
	return out
}

func (b *browser) blockedHost() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.blocked
}

func (b *browser) navigate(ctx context.Context, url string) error {
	var res struct {
		Error string `json:"errorText"`
	}
	if err := b.cdp.call(ctx, b.pageSession(), "Page.navigate", map[string]any{"url": url}, &res); err != nil {
		return err
	}
	if res.Error != "" {
		return errors.New("meetingengine: the page did not load: " + res.Error)
	}
	return nil
}

// eval runs an expression in one session and unmarshals its value into out.
func (b *browser) eval(ctx context.Context, session, expression string, out any) error {
	ctx, done := context.WithTimeout(ctx, 10*time.Second)
	defer done()
	var res struct {
		Result struct {
			Value json.RawMessage `json:"value"`
		} `json:"result"`
		Exception *struct {
			Text string `json:"text"`
		} `json:"exceptionDetails"`
	}
	err := b.cdp.call(ctx, session, "Runtime.evaluate", map[string]any{
		"expression": expression, "returnByValue": true, "awaitPromise": true, "userGesture": true,
	}, &res)
	if err != nil {
		return err
	}
	if res.Exception != nil {
		return errors.New("meetingengine: the page script failed: " + res.Exception.Text)
	}
	if out == nil || len(res.Result.Value) == 0 {
		return nil
	}
	return json.Unmarshal(res.Result.Value, out)
}

func (b *browser) screenshot(ctx context.Context) ([]byte, error) {
	var res struct {
		Data string `json:"data"`
	}
	ctx, done := context.WithTimeout(ctx, 15*time.Second)
	defer done()
	if err := b.cdp.call(ctx, b.pageSession(), "Page.captureScreenshot", map[string]any{"format": "png"}, &res); err != nil {
		return nil, err
	}
	return base64.StdEncoding.DecodeString(res.Data)
}

// close ends the browser and its children and removes a temporary profile. It is safe to call twice.
func (b *browser) close() {
	if b.cdp != nil {
		// Asked, not waited for: a browser that does not answer is killed below all the same.
		b.spawn(func() { b.quietCall("", "Browser.close", nil) })
	}
	b.mu.Lock()
	b.closing = true
	b.mu.Unlock()
	if b.pid != 0 {
		select {
		case <-b.exited:
		case <-time.After(3 * time.Second):
		}
	}
	if b.cancel != nil {
		b.cancel()
	}
	if b.pid != 0 {
		<-b.exited
	}
	for _, p := range b.pipes {
		_ = p.Close()
	}
	if b.cdp != nil {
		<-b.cdp.dispatched
	}
	b.work.Wait()
	if b.remove {
		for range 20 {
			if os.RemoveAll(b.profile) == nil {
				break
			}
			time.Sleep(50 * time.Millisecond)
		}
	}
}
