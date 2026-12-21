package machinehttp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
)

// Stream deadlines bound a transfer that has no total duration: a connection that cannot be dialled or
// shaken hands in time fails, and so does a server that does not answer the headers in time. The idle
// time of a transfer that moves bytes is set by the caller of [NewStreamClient].
const (
	streamDialTimeout   = 10 * time.Second
	streamTLSTimeout    = 10 * time.Second
	streamHeaderTimeout = 2 * time.Minute
)

// StreamClient moves archive bodies between a host and its Orchestrator. Unlike [Client] it has no total
// timeout, because an archive of gigabytes legitimately takes long: every read or write that moves bytes
// renews an idle deadline, and a transfer that moves nothing for the idle time is cancelled. Redirects are
// refused, so a signed request never reaches an address it was not made for. Answers are read with a bound
// of [MaxBody]. It is safe for concurrent use.
type StreamClient struct {
	http *http.Client
	idle time.Duration
}

// NewStreamClient builds a streaming client whose transfers stop after idle without progress. idle must be
// positive.
func NewStreamClient(idle time.Duration) (*StreamClient, error) {
	if idle <= 0 {
		return nil, errors.New("stream idle time must be positive")
	}
	dialer := &net.Dialer{Timeout: streamDialTimeout, KeepAlive: 30 * time.Second}
	transport := http.DefaultTransport.(*http.Transport).Clone() //nolint:forcetypeassert // DefaultTransport is always *http.Transport
	transport.DialContext = dialer.DialContext
	transport.TLSHandshakeTimeout = streamTLSTimeout
	// The answer to an upload comes after its last byte, so the header deadline starts once the body is written.
	transport.ResponseHeaderTimeout = streamHeaderTimeout
	return &StreamClient{http: &http.Client{Transport: transport, CheckRedirect: refuseRedirect}, idle: idle}, nil
}

// refuseRedirect returns the redirect answer itself, which the caller then refuses as a status.
func refuseRedirect(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }

// Upload sends exactly size bytes read from body to url as a POST with headers, and returns the answer body of
// a 200, bounded by [MaxBody]. The body must hold at least size bytes; a shorter one fails the upload. The
// transfer is cancelled when ctx ends or when no byte moves for the idle time. The idle time keeps running after
// the last byte until the answer arrives, because the transport may still be sending it; the header deadline
// applies on top. A refused answer is a *wire.Error when it carries one, and [UnavailableError] otherwise.
func (c *StreamClient) Upload(ctx context.Context, url string, headers http.Header, body io.Reader, size int64) ([]byte, error) {
	return c.send(ctx, http.MethodPost, url, headers, body, size)
}

// Put is [StreamClient.Upload] with the method PUT, for a call that stores bytes under the address it names, so a repeat is the
// same call (the files of a Work).
func (c *StreamClient) Put(ctx context.Context, url string, headers http.Header, body io.Reader, size int64) ([]byte, error) {
	return c.send(ctx, http.MethodPut, url, headers, body, size)
}

// send streams size bytes of body with method; see [StreamClient.Upload].
func (c *StreamClient) send(ctx context.Context, method, url string, headers http.Header, body io.Reader, size int64) ([]byte, error) {
	if size < 0 {
		return nil, errors.New("upload size must not be negative")
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	guard := newIdleGuard(c.idle, cancel)
	defer guard.stop()
	var payload io.Reader = http.NoBody
	if size > 0 {
		payload = &progressBody{r: body, left: size, guard: guard}
	}
	req, err := http.NewRequestWithContext(ctx, method, url, payload)
	if err != nil {
		return nil, fmt.Errorf("build upload: %w", err)
	}
	req.ContentLength = size
	copyHeaders(req.Header, headers)
	injectTrace(req)
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, unavailable(err)
	}
	defer resp.Body.Close() //nolint:errcheck // read-only body
	guard.touch()
	raw, err := readBounded(&touchReader{r: resp.Body, guard: guard})
	if err != nil {
		return nil, unavailable(err)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, refusal(raw, resp.StatusCode)
	}
	return raw, nil
}

// Download fetches url as a GET with headers and writes its body to w. A body larger than maxBytes fails the
// download, and so does a body that ends before its declared length. The transfer is cancelled when ctx ends
// or when no byte arrives for the idle time. Non-200 answers are refused as in [StreamClient.Upload]. The bytes
// written to w before a failure are not undone; the caller discards them.
func (c *StreamClient) Download(ctx context.Context, url string, headers http.Header, w io.Writer, maxBytes int64) error {
	_, err := c.DownloadWithHeader(ctx, url, headers, w, maxBytes)
	return err
}

// DownloadWithHeader is [StreamClient.Download] that also returns the header of the 200 answer, for a call whose answer names
// facts about its body.
func (c *StreamClient) DownloadWithHeader(ctx context.Context, url string, headers http.Header, w io.Writer, maxBytes int64) (http.Header, error) {
	if maxBytes < 0 {
		return nil, errors.New("download limit must not be negative")
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	guard := newIdleGuard(c.idle, cancel)
	defer guard.stop()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, http.NoBody)
	if err != nil {
		return nil, fmt.Errorf("build download: %w", err)
	}
	copyHeaders(req.Header, headers)
	injectTrace(req)
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, unavailable(err)
	}
	defer resp.Body.Close() //nolint:errcheck // read-only body
	guard.touch()
	if resp.StatusCode != http.StatusOK {
		raw, err := readBounded(&touchReader{r: resp.Body, guard: guard})
		if err != nil {
			return nil, unavailable(err)
		}
		return nil, refusal(raw, resp.StatusCode)
	}
	if resp.ContentLength > maxBytes {
		return nil, unavailable(errors.New("download exceeds its limit"))
	}
	n, err := io.Copy(w, io.LimitReader(&touchReader{r: resp.Body, guard: guard}, maxBytes+1))
	if err != nil {
		return nil, unavailable(err)
	}
	if n > maxBytes {
		return nil, unavailable(errors.New("download exceeds its limit"))
	}
	return resp.Header.Clone(), nil
}

// copyHeaders adds every header of src to dst; a nil src adds nothing.
func copyHeaders(dst, src http.Header) {
	for key, values := range src {
		for _, value := range values {
			dst.Add(key, value)
		}
	}
}

// readBounded reads at most [MaxBody] bytes of r and fails when there are more.
func readBounded(r io.Reader) ([]byte, error) {
	raw, err := io.ReadAll(io.LimitReader(r, MaxBody+1))
	if err != nil {
		return nil, err
	}
	if len(raw) > MaxBody {
		return nil, errors.New("answer exceeds its limit")
	}
	return raw, nil
}

// refusal turns a non-200 answer body into the error of the call: the wire error it carries, or an unavailable
// error that names only the status.
func refusal(raw []byte, status int) error {
	var we wire.Error
	if json.Unmarshal(raw, &we) == nil && we.Code != "" {
		return &we
	}
	return unavailable(&StatusError{Status: status})
}

// StatusError is the cause of an unavailable error whose answer carried no wire error, only a status: a peer that does not know the
// route (an older Orchestrator) answers a bare 404 this way, and a caller that must tell it from a refusal reads it with errors.As.
type StatusError struct{ Status int }

// Error implements error.
func (e *StatusError) Error() string { return fmt.Sprintf("stream status %d", e.Status) }

// idleGuard cancels a transfer when no byte has moved for its idle time. touch renews the deadline after
// progress; stop disarms it when the call returns.
type idleGuard struct {
	timer *time.Timer
	idle  time.Duration
}

// newIdleGuard arms a guard that calls cancel after idle without a touch.
func newIdleGuard(idle time.Duration, cancel context.CancelFunc) *idleGuard {
	return &idleGuard{timer: time.AfterFunc(idle, cancel), idle: idle}
}

// touch renews the idle deadline; it is safe to call from the transport's goroutines.
func (g *idleGuard) touch() { g.timer.Reset(g.idle) }

// stop disarms the guard; a later touch re-arms it, which only cancels a finished transfer.
func (g *idleGuard) stop() { g.timer.Stop() }

// progressBody hands exactly left bytes of r to the transport and renews the idle deadline on every byte it
// hands over. A source that ends early is an unexpected end. Reaching the end does not disarm the guard: the
// transport may still be sending the last bytes under flow control, so the guard runs until the call returns.
type progressBody struct {
	r     io.Reader
	left  int64
	guard *idleGuard
}

// Read implements io.Reader for the transport.
func (p *progressBody) Read(b []byte) (int, error) {
	if p.left <= 0 {
		return 0, io.EOF
	}
	if int64(len(b)) > p.left {
		b = b[:p.left]
	}
	n, err := p.r.Read(b)
	p.left -= int64(n)
	if n > 0 {
		p.guard.touch()
	}
	if err == io.EOF && p.left > 0 {
		err = io.ErrUnexpectedEOF
	}
	return n, err
}

// touchReader renews the idle deadline on every read that moves bytes.
type touchReader struct {
	r     io.Reader
	guard *idleGuard
}

// Read implements io.Reader for the answer body.
func (t *touchReader) Read(b []byte) (int, error) {
	n, err := t.r.Read(b)
	if n > 0 {
		t.guard.touch()
	}
	return n, err
}
