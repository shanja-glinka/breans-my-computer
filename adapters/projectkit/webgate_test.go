package projectkit

import (
	"bufio"
	"context"
	"crypto/tls"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// The gate lets a run to the two servers of the fonts and to no other: not by its address, not by another port, and not by another name
// inside a connection to one of the two, for behind that address Google serves every site it has.
func TestTheGateOfTheFontsOpensTwoServers(t *testing.T) {
	google := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "font") }))
	defer google.Close()
	var dialled atomic.Int32
	kit := &Kit{Dial: func(ctx context.Context, network, _ string) (net.Conn, error) {
		dialled.Add(1)
		return (&net.Dialer{}).DialContext(ctx, network, google.Listener.Addr().String())
	}}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	gate := kit.openFonts(l)
	defer gate.close()

	// get asks the gate for target and the server behind it for a page under the name server; "" as the name sends no TLS at all.
	get := func(target, server string) string {
		conn, err := net.Dial("tcp", l.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = conn.Close() }()
		_ = conn.SetDeadline(time.Now().Add(20 * time.Second))
		_, _ = io.WriteString(conn, "CONNECT "+target+" HTTP/1.1\r\nHost: "+target+"\r\n\r\n")
		resp, err := http.ReadResponse(bufio.NewReader(conn), &http.Request{Method: http.MethodConnect})
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		if resp.StatusCode != http.StatusOK {
			said, _ := io.ReadAll(resp.Body)
			return resp.Status + " " + string(said)
		}
		inner := net.Conn(conn)
		if server != "" {
			inner = tls.Client(conn, &tls.Config{ServerName: server, InsecureSkipVerify: true})
		}
		_, _ = io.WriteString(inner, "GET / HTTP/1.1\r\nHost: x\r\nConnection: close\r\n\r\n")
		said, _ := io.ReadAll(inner)
		return string(said)
	}
	for _, name := range []string{"fonts.googleapis.com", "fonts.gstatic.com"} {
		if said := get(name+":443", name); !strings.HasSuffix(said, "font") {
			t.Errorf("%s: %q", name, said)
		}
	}
	for _, name := range []string{"www.google.com", "fonts.gstatic.com", ""} {
		if said := get("fonts.googleapis.com:443", name); said != "" {
			t.Errorf("%q under the name of the fonts: %q", name, said)
		}
	}
	before := dialled.Load()
	for _, target := range []string{"example.com:443", "fonts.googleapis.com:80", "fonts.googleapis.com.example.com:443", "127.0.0.1:443"} {
		if said := get(target, "fonts.googleapis.com"); !strings.HasPrefix(said, "403") || !strings.Contains(said, onlyFonts) {
			t.Errorf("%s: %q", target, said)
		}
	}
	resp, err := http.Get("http://" + l.Addr().String() + "/")
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden || dialled.Load() != before {
		t.Errorf("a request without a tunnel: %d; %d connections were opened for refused addresses", resp.StatusCode, dialled.Load()-before)
	}
	if closed := gate.closed(); !slices.Contains(closed, `"example.com:443"`) || !strings.Contains(strings.Join(closed, " "), "www.google.com") {
		t.Errorf("the log does not name what was refused: %q", closed)
	}
}

// Only a run in a folder with a package.json is led to the gate, and it is told in words what is closed.
func TestOnlyARunOfAJavaScriptProjectHasTheGate(t *testing.T) {
	curl, err := exec.LookPath("curl")
	if err != nil {
		t.Skip("no curl on this computer")
	}
	g := newGuarded(t, map[string]string{"package.json": "{}", "api/a.txt": "a"})
	ask := curl + " -sS -m 10 https://example.com; env | grep -i '^https_proxy'"
	if log, _ := g.sh(runAccess(command{dir: g.a}), ask); !strings.Contains(log, onlyFonts) || !strings.Contains(log, "HTTPS_PROXY=http://127.0.0.1:") {
		t.Errorf("a site:\n%s", log)
	}
	if log, _ := g.sh(runAccess(command{dir: g.a + "/api"}), ask); strings.Contains(strings.ToLower(log), "https_proxy=") {
		t.Errorf("a project of another stack:\n%s", log)
	}
}
