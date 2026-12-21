package machinehttp

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
)

// StreamDownload is the open answer of a GET: the header and the declared length of a 200, and its body, which is read under the
// idle deadline of the client that opened it.
type StreamDownload struct {
	// Header is the header of the answer.
	Header http.Header
	// ContentLength is the declared length of the body, or -1 when the answer declared none.
	ContentLength int64
	// Body is the answer body; every read that moves bytes renews the idle deadline. Closing it ends the transfer, whether or not it
	// was read to its end.
	Body io.ReadCloser
}

// Open starts a GET of url with headers and returns the answer once its header arrived, for a caller that must pass the header
// on before the first byte (a proxy). It is [StreamClient.DownloadWithHeader] without the copy: the caller reads Body, and the
// transfer is cancelled when ctx ends or when no byte arrives for the idle time. A non-200 answer is refused as in
// [StreamClient.Upload] and nothing is returned to close.
func (c *StreamClient) Open(ctx context.Context, url string, headers http.Header) (*StreamDownload, error) {
	ctx, cancel := context.WithCancel(ctx)
	guard := newIdleGuard(c.idle, cancel)
	fail := func(err error) (*StreamDownload, error) {
		guard.stop()
		cancel()
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, http.NoBody)
	if err != nil {
		return fail(fmt.Errorf("build download: %w", err))
	}
	copyHeaders(req.Header, headers)
	injectTrace(req)
	resp, err := c.http.Do(req)
	if err != nil {
		return fail(unavailable(err))
	}
	guard.touch()
	if resp.StatusCode != http.StatusOK {
		raw, err := readBounded(&touchReader{r: resp.Body, guard: guard})
		_ = resp.Body.Close()
		if err != nil {
			return fail(unavailable(err))
		}
		return fail(refusal(raw, resp.StatusCode))
	}
	return &StreamDownload{
		Header: resp.Header.Clone(), ContentLength: resp.ContentLength,
		Body: &openBody{r: &touchReader{r: resp.Body, guard: guard}, closer: resp.Body, guard: guard, cancel: cancel},
	}, nil
}

// openBody is the body of a [StreamDownload].
type openBody struct {
	r      io.Reader
	closer io.Closer
	guard  *idleGuard
	cancel context.CancelFunc
}

// Read implements io.Reader.
func (b *openBody) Read(p []byte) (int, error) { return b.r.Read(p) }

// Close ends the transfer: it disarms the guard, cancels the request and closes the connection body.
func (b *openBody) Close() error {
	b.guard.stop()
	b.cancel()
	return errors.Join(b.closer.Close())
}
