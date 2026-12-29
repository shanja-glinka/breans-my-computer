package projectkit

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/projectjobs"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/platform/tlshello"
)

var (
	localAddress = regexp.MustCompile(`https?://(?:localhost|127\.0\.0\.1|0\.0\.0\.0|\[::1?\])(?::\d{1,5})?(?:/[^\s"'<>)\]]*)?`)
	ansi         = regexp.MustCompile("\x1b\\[[0-9;?]*[A-Za-z]")
)

// otherAnswerWait is how long an address that answers with no page waits for one that has a page.
const otherAnswerWait = 5 * time.Second

// look starts the server of the project, opens its page, does the steps, takes the picture and stops the server.
func (k *Kit) look(ctx context.Context, r projectjobs.Request, script command, files projectjobs.Files, log *os.File, out *projectjobs.Outcome) {
	if r.Page == nil || k.Look == nil {
		out.Reason, out.Detail = projectjobs.ReasonPage, "нечего открыть"
		return
	}
	port, err := freePort(ctx)
	if err != nil {
		out.Reason, out.Detail = projectjobs.ReasonBroken, "нет свободного порта"
		return
	}
	script.env = append(slices.Clone(script.env), "PORT="+strconv.Itoa(port))
	for i, word := range script.argv {
		script.argv[i] = strings.ReplaceAll(word, portMark, strconv.Itoa(port))
	}
	at := size(log)
	guarded, cage, err := k.guard(ctx, r.Folder, script, runAccess(script))
	if err != nil {
		failed(out, err)
		return
	}
	defer cage.clean()
	defer func() { cage.sayClosed(log) }()
	server, err := k.start(guarded, log)
	if err != nil {
		failed(out, err)
		return
	}
	stopped := false
	stop := func() int { stopped = true; return server.stop() }
	defer func() {
		if !stopped {
			stop()
		}
	}()
	ctx, full := context.WithCancelCause(ctx)
	defer full(nil)
	over := ctx.Done()
	go func() {
		tick := time.NewTicker(time.Second)
		defer tick.Stop()
		for {
			select {
			case <-over:
				return
			case <-tick.C:
				if logFull(log) {
					full(errLogFull)
				}
			}
		}
	}()
	overflowed := func() bool {
		if !errors.Is(context.Cause(ctx), errLogFull) {
			return false
		}
		out.Reason, out.Detail = projectjobs.ReasonBroken, errLogFull.Error()
		return true
	}
	base := k.ready(ctx, server, cage, port, func() string { return since(log.Name(), at, 256<<10) })
	if overflowed() {
		return
	}
	select {
	case <-server.ended:
		if !server.guarded() {
			failed(out, errUnguarded)
			return
		}
		out.Reason, out.ExitCode = projectjobs.ReasonServerExited, stop()
		return
	default:
	}
	if base == nil {
		out.Reason = projectjobs.ReasonServerSilent
		return
	}
	if r.Page.Path != "" {
		ref, err := url.Parse(r.Page.Path)
		if err != nil || ref.IsAbs() || ref.Host != "" || !strings.HasPrefix(r.Page.Path, "/") {
			out.Reason, out.Detail = projectjobs.ReasonPage, "путь страницы начинается с / и не содержит адреса сервера"
			return
		}
		base = base.ResolveReference(ref)
	}
	if cage.dial != nil {
		closed, err := forward(ctx, base, cage)
		if err != nil {
			out.Reason, out.Detail = projectjobs.ReasonBroken, err.Error()
			return
		}
		defer closed()
	}
	seen, err := k.visit(ctx, base.String(), r.Page, files)
	if overflowed() {
		return
	}
	if err != nil {
		out.Reason, out.Detail = projectjobs.ReasonPage, err.Error()
		return
	}
	out.Page = &seen
}

// visit opens one page in the isolated browser and records its evidence.
func (k *Kit) visit(ctx context.Context, address string, page *projectjobs.Page, files projectjobs.Files) (projectjobs.PageSeen, error) {
	ctx, cancel := context.WithTimeout(ctx, k.pageLimit)
	defer cancel()
	seen, err := k.Look(ctx, PageRequest{URL: address, Steps: page.Steps, Width: page.Width, Height: page.Height, Shot: files.Shot, Cover: files.Cover})
	if err == nil && files.Shot != "" {
		_, statErr := os.Stat(files.Shot)
		seen.Shot = statErr == nil
	}
	return seen, err
}

// serves reports the command of a server: the port in its words is known to a look alone.
func (c command) serves() bool {
	return slices.ContainsFunc(c.argv, func(word string) bool { return strings.Contains(word, portMark) })
}

// ready waits until the server answers and returns its address: the one it prints, or the port it was given. A server that has
// ended or stays silent has none.
func (k *Kit) ready(ctx context.Context, server *process, cage cage, port int, printed func() string) *url.URL {
	ctx, cancel := context.WithTimeout(ctx, k.readyLimit)
	defer cancel()
	client := &http.Client{Timeout: 30 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	if cage.dial != nil {
		client.Transport = &http.Transport{DisableKeepAlives: true, DialContext: func(ctx context.Context, _, address string) (net.Conn, error) {
			_, number, err := net.SplitHostPort(address)
			if err != nil {
				return nil, err
			}
			port, err := strconv.Atoi(number)
			if err != nil {
				return nil, err
			}
			return cage.dial(ctx, port)
		}}
	}
	var other *url.URL
	var otherAt time.Time
	for {
		for _, address := range addresses(printed(), port) {
			page, answers := asks(ctx, client, address)
			switch {
			case !answers || cage.dial == nil && !k.serves(ctx, server, address): // a network of its own holds no neighbour
			case page:
				return address
			case other == nil:
				other, otherAt = address, time.Now()
			}
		}
		if other != nil && time.Since(otherAt) > otherAnswerWait {
			return other
		}
		select {
		case <-server.ended:
			return nil
		case <-ctx.Done():
			return other
		case <-time.After(300 * time.Millisecond):
		}
	}
}

// forward opens the port of a server that lives in a network of its own on this computer, under the same number, for the browser.
func forward(ctx context.Context, address *url.URL, cage cage) (closed func(), err error) {
	port, err := strconv.Atoi(portOf(address))
	if err != nil {
		return nil, err
	}
	var lc net.ListenConfig
	l, err := lc.Listen(ctx, "tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)))
	if err != nil {
		return nil, errors.New("порт " + strconv.Itoa(port) + " занят другой программой этого компьютера, страница не открыта")
	}
	go func() {
		for {
			conn, err := l.Accept()
			if err != nil {
				return
			}
			go func() {
				up, err := cage.dial(ctx, port)
				if err != nil {
					_ = conn.Close()
					return
				}
				tlshello.Join(conn, up)
			}()
		}
	}()
	return func() { _ = l.Close() }, nil
}

// addresses lists where the server may answer: the port it was given, then the local addresses it printed, in their order. A server
// may print the address of its neighbour, such as the API it asks, so its own port goes first.
func addresses(printed string, port int) []*url.URL {
	var out []*url.URL
	add := func(raw string) {
		u, err := url.Parse(strings.TrimRight(raw, ".,;:"))
		if err != nil {
			return
		}
		if host := u.Hostname(); host == "0.0.0.0" || host == "::" {
			u.Host = net.JoinHostPort("localhost", portOf(u))
		}
		if !slices.ContainsFunc(out, func(o *url.URL) bool { return o.Host == u.Host && o.Scheme == u.Scheme }) {
			out = append(out, u)
		}
	}
	add("http://127.0.0.1:" + strconv.Itoa(port) + "/")
	add("http://localhost:" + strconv.Itoa(port) + "/")
	for _, raw := range localAddress.FindAllString(ansi.ReplaceAllString(printed, ""), 16) {
		add(raw)
	}
	return out
}

func portOf(u *url.URL) string {
	if p := u.Port(); p != "" {
		return p
	}
	if u.Scheme == "https" {
		return "443"
	}
	return "80"
}

func asks(ctx context.Context, client *http.Client, address *url.URL) (page, answers bool) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, address.String(), http.NoBody)
	if err != nil {
		return false, false
	}
	req.Header.Set("Accept", "text/html")
	resp, err := client.Do(req) // an address of this computer the server of the project printed
	if err != nil {
		return false, false
	}
	_, _ = io.CopyN(io.Discard, resp.Body, 64<<10)
	_ = resp.Body.Close()
	return strings.Contains(resp.Header.Get("Content-Type"), "text/html") || resp.StatusCode/100 == 3, true
}

func freePort(ctx context.Context) (int, error) {
	var lc net.ListenConfig
	l, err := lc.Listen(ctx, "tcp", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}
	defer func() { _ = l.Close() }()
	return l.Addr().(*net.TCPAddr).Port, nil //nolint:forcetypeassert // a TCP listener has a TCP address
}
