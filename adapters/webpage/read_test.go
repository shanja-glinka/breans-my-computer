package webpage

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/platform/netguard"
)

// TestPageRefusals checks both the address before a request and the socket selected after resolution.
func TestPageRefusals(t *testing.T) {
	for _, address := range []string{"127.0.0.1:443", "10.9.8.7:443", "169.254.169.254:443", "[::1]:443", "[::ffff:127.0.0.1]:443"} {
		if err := (&proxy{}).control("tcp", address, nil); !errors.Is(err, netguard.ErrRefused) {
			t.Fatal(address, err)
		}
		if _, err := pageURL("https://" + address); err == nil {
			t.Fatal(address)
		}
	}
	local, err := net.InterfaceAddrs()
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range local {
		if p, err := netip.ParsePrefix(a.String()); err == nil && publicAddress(p.Addr()) {
			t.Fatalf("local address was accepted")
		}
	}
	for _, raw := range []string{"http://example.org", "https://me:password@example.org", "https://example.org/?q=a%40example.org", "https://example.org/?q=a%2540example.org", "https://example.org/?q=%2B1-234-567-8900", "https://example.org/?q=" + strings.Repeat("x", 40), "https://example.org/?q=" + strings.Repeat("Ab3+", 9), "https://example.org/?" + strings.Repeat("a&", 101)} {
		if _, err := pageURL(raw); err == nil {
			t.Fatal("unsafe URL accepted")
		}
	}
}

// TestPageReadUsesNoAmbientCredentials follows redirects through a trusted local TLS transport only.
func TestPageReadUsesNoAmbientCredentials(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.UserAgent() != "Breans" || r.Header.Get("Cookie") != "" || r.Referer() != "" || r.Header.Get("Authorization") != "" {
			t.Error("unexpected request metadata")
		}
		switch r.URL.Path {
		case "/start":
			w.Header().Set("Set-Cookie", "id=secret")
			http.Redirect(w, r, "/ok", http.StatusFound)
		case "/ok":
			w.Header().Set("Content-Type", "text/html")
			_, _ = w.Write([]byte("<title>Rule &amp; date</title><p>Limit 20%</p><script>hidden</script>"))
		case "/big":
			w.Header().Set("Content-Type", "text/plain")
			_, _ = w.Write([]byte(strings.Repeat("z", maxBodyBytes+4)))
		case "/pdf":
			w.Header().Set("Content-Type", "application/pdf")
		case "/local":
			http.Redirect(w, r, "https://127.0.0.1/", http.StatusFound)
		case "/http":
			http.Redirect(w, r, "http://example.org/", http.StatusFound)
		case "/loop":
			http.Redirect(w, r, "/loop", http.StatusFound)
		case "/query":
			http.Redirect(w, r, "/ok?q=x%40example.org", http.StatusFound)
		default:
			http.Error(w, "private details", http.StatusForbidden)
		}
	}))
	defer server.Close()
	tr := server.Client().Transport.(*http.Transport).Clone()
	tr.TLSClientConfig.ServerName = "example.com"
	tr.DialContext = func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, server.Listener.Addr().String())
	}
	defer tr.CloseIdleConnections()
	read := func(path string) (Page, error) { return readPage(t.Context(), "https://example.com/"+path, tr) }
	p, err := read("start")
	if err != nil || p.Title != "Rule & date" || p.Text != "Limit 20%" || p.URL != "https://example.com/ok" {
		t.Fatalf("%+v %v", p, err)
	}
	p, err = read("big")
	if err != nil || len(p.Text) != maxBodyBytes {
		t.Fatal(len(p.Text), err)
	}
	for _, path := range []string{"pdf", "local", "http", "loop", "query", "denied"} {
		if _, err := read(path); err == nil || strings.Contains(err.Error(), "private details") {
			t.Errorf("%s: %v", path, err)
		}
	}
}
