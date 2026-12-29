package tlshello

import (
	"bufio"
	"bytes"
	"crypto/tls"
	"net"
	"net/http/httptest"
	"testing"
	"time"
)

func TestVariableTLSName(t *testing.T) {
	client, reader := net.Pipe()
	defer func() { _ = reader.Close() }()
	_ = client.SetDeadline(time.Now().Add(2 * time.Second))
	go func() {
		defer func() { _ = client.Close() }()
		_ = tls.Client(client, &tls.Config{ServerName: "allowed.example", MinVersion: tls.VersionTLS12}).HandshakeContext(t.Context())
	}()
	name, raw := helloOf(reader)
	if name != "allowed.example" || len(raw) == 0 {
		t.Fatal("missing server name")
	}
	checkRefused(t, raw, name)
	for _, line := range []string{"GET / HTTP/1.1", "CONNECT another.example:443 HTTP/1.1"} {
		checkRefused(t, []byte(line+"\r\n\r\n"), "")
	}
}

type testTunnel struct {
	*httptest.ResponseRecorder
	input []byte
}

func (w testTunnel) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	down := new(recordedConn)
	return down, bufio.NewReadWriter(bufio.NewReader(bytes.NewReader(w.input)), bufio.NewWriter(down)), nil
}

type recordedConn struct {
	net.Conn
	sent bytes.Buffer
}

func (c *recordedConn) Write(data []byte) (int, error) { return c.sent.Write(data) }
func (*recordedConn) Close() error                     { return nil }
func (*recordedConn) SetReadDeadline(time.Time) error  { return nil }

func checkRefused(t *testing.T, data []byte, expected string) {
	t.Helper()
	up := new(recordedConn)
	name, rejected := Forward(t.Context(), testTunnel{httptest.NewRecorder(), data}, up, "different.example")
	if !rejected || name != expected || up.sent.Len() != 0 {
		t.Fatal("a mismatched TLS name or nested CONNECT reached the upstream")
	}
}
