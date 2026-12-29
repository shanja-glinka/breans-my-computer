// Package tlshello checks the visible TLS server name of a CONNECT tunnel.
package tlshello

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net"
	"net/http"
	"slices"
	"time"
)

const (
	helloWait = 10 * time.Second
	maxHello  = 64 << 10
	// encryptedHello is the number of the extension of TLS that hides the true name of the server (RFC 9849).
	encryptedHello = 0xfe0d
)

// Forward sends a tunnel to up only after its TLS client names server.
// It returns the offered name on a mismatch. The caller closes up.
func Forward(ctx context.Context, w http.ResponseWriter, up net.Conn, server string) (string, bool) {
	down, buffered, err := http.NewResponseController(w).Hijack()
	if err != nil {
		return "", false
	}
	defer func() { _ = down.Close() }()
	defer context.AfterFunc(ctx, func() { _ = up.Close(); _ = down.Close() })()
	if _, err := io.WriteString(down, "HTTP/1.1 200 Connection established\r\n\r\n"); err != nil {
		return "", false
	}
	_ = down.SetReadDeadline(time.Now().Add(helloWait))
	named, hello := helloOf(buffered)
	if named != server {
		return named, true
	}
	_ = down.SetReadDeadline(time.Time{})
	if _, err := up.Write(hello); err != nil {
		return "", false
	}
	Join(up, &buffer{Conn: down, from: buffered})
	return "", false
}

// helloOf reads the first message of a TLS connection and returns the server it names with every byte that was read; the name is "" for
// anything else, and for a message that hides its true name.
func helloOf(from io.Reader) (server string, read []byte) {
	var kept bytes.Buffer
	seen := errors.New("seen")
	config := &tls.Config{MinVersion: tls.VersionTLS12, GetConfigForClient: func(hello *tls.ClientHelloInfo) (*tls.Config, error) {
		if !slices.Contains(hello.Extensions, encryptedHello) {
			server = hello.ServerName
		}
		return nil, seen // the gate only listens: the connection is of the two ends
	}}
	_ = tls.Server(&buffer{from: io.TeeReader(io.LimitReader(from, maxHello), &kept)}, config).HandshakeContext(context.Background())
	return server, kept.Bytes()
}

// buffer is a connection whose reads come from another reader. Without a connection it swallows what is written to it.
type buffer struct {
	net.Conn
	from io.Reader
}

func (b *buffer) Read(p []byte) (int, error) { return b.from.Read(p) }

func (b *buffer) Write(p []byte) (int, error) {
	if b.Conn == nil {
		return len(p), nil
	}
	return b.Conn.Write(p)
}

func (b *buffer) Close() error {
	if b.Conn == nil {
		return nil
	}
	return b.Conn.Close()
}

// CloseWrite tells the other end that nothing more comes.
func (b *buffer) CloseWrite() error {
	if c, ok := b.Conn.(interface{ CloseWrite() error }); ok {
		return c.CloseWrite()
	}
	return nil
}

// Join carries the bytes between two connections until both sides are done.
func Join(a, b net.Conn) {
	defer func() { _ = a.Close(); _ = b.Close() }()
	done := make(chan struct{})
	half := func(to, from net.Conn) {
		_, _ = io.Copy(to, from)
		if c, ok := to.(interface{ CloseWrite() error }); ok {
			_ = c.CloseWrite()
		}
	}
	go func() { defer close(done); half(a, b) }()
	half(b, a)
	<-done
}
