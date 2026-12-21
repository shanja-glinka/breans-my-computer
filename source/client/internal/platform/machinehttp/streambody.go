package machinehttp

import (
	"context"
	"crypto/sha256"
	"errors"
	"io"
	"net/http"
	"time"
)

type declaredDigestKey struct{}

// WithDeclaredBodyDigest returns ctx carrying the sha256 (32 raw bytes) the verified machine assertion of a streaming request
// declared for its body; the service-auth middleware sets it before the handler runs.
func WithDeclaredBodyDigest(ctx context.Context, sum []byte) context.Context {
	return context.WithValue(ctx, declaredDigestKey{}, append([]byte(nil), sum...))
}

// DeclaredBodyDigest returns the sha256 the assertion declared for the body of the request, or false when the request did not
// pass a streaming verifier.
func DeclaredBodyDigest(ctx context.Context) ([]byte, bool) {
	sum, ok := ctx.Value(declaredDigestKey{}).([]byte)
	return sum, ok && len(sum) == sha256.Size
}

// ErrBodyTooLarge reports a streamed body larger than its bound.
var ErrBodyTooLarge = errors.New("request body exceeds its limit")

// IdleBody reads the body of a request that has no total deadline: every read that moves bytes renews a read deadline of idle
// on the connection, and the body is cut with [ErrBodyTooLarge] after more than limit bytes. A server that cannot set the
// deadline (a test recorder) still bounds the size. It never buffers: the caller consumes the returned reader.
func IdleBody(w http.ResponseWriter, r *http.Request, limit int64, idle time.Duration) io.Reader {
	return &idleBody{r: r.Body, left: limit, idle: idle, ctl: http.NewResponseController(w)}
}

type idleBody struct {
	r    io.Reader
	left int64
	idle time.Duration
	ctl  *http.ResponseController
}

// Read implements io.Reader.
func (b *idleBody) Read(p []byte) (int, error) {
	if b.idle > 0 {
		_ = b.ctl.SetReadDeadline(time.Now().Add(b.idle)) // an unsupported writer keeps the size bound only
	}
	if b.left < 0 {
		return 0, ErrBodyTooLarge
	}
	if int64(len(p)) > b.left+1 {
		p = p[:b.left+1]
	}
	n, err := b.r.Read(p)
	b.left -= int64(n)
	if b.left < 0 {
		return n, ErrBodyTooLarge
	}
	return n, err
}
