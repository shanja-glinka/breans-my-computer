package telegramclient

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"log/slog"
	"time"

	"github.com/gotd/td/bin"
	"github.com/gotd/td/tg"
)

// fakeSealer seals with a checksum bound to aad. It detects tampering and a value sealed for another
// purpose; it does not hide the content, so it is for tests only.
type fakeSealer struct{}

// Seal appends a checksum of aad and plain to plain.
func (fakeSealer) Seal(plain, aad []byte) ([]byte, error) {
	sum := sha256.Sum256(append(append([]byte{}, aad...), plain...))
	return append(append([]byte{}, plain...), sum[:]...), nil
}

// Open checks the checksum and returns the plain part.
func (fakeSealer) Open(sealed, aad []byte) ([]byte, error) {
	if len(sealed) < sha256.Size {
		return nil, errors.New("sealed value is too short")
	}
	plain := sealed[:len(sealed)-sha256.Size]
	sum := sha256.Sum256(append(append([]byte{}, aad...), plain...))
	if !bytes.Equal(sum[:], sealed[len(plain):]) {
		return nil, errors.New("sealed value does not match")
	}
	return plain, nil
}

// fakeInvoker answers Telegram calls in tests; it is the tg.Invoker of a test connection.
type fakeInvoker func(input bin.Encoder, output bin.Decoder) error

// Invoke forwards the call to the fake.
func (f fakeInvoker) Invoke(_ context.Context, input bin.Encoder, output bin.Decoder) error {
	return f(input, output)
}

// testNow is the clock of the tests.
func testNow() time.Time {
	return time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)
}

// discardLog returns a logger that writes nowhere.
func discardLog() *slog.Logger {
	return slog.New(slog.DiscardHandler)
}

// newTestConn builds a connection over a fake invoker, without a network.
func newTestConn(inv fakeInvoker) *conn {
	return &conn{
		api:         tg.NewClient(inv),
		peers:       newPeerCache(),
		now:         testNow,
		log:         discardLog(),
		maxUpload:   1 << 20,
		maxDownload: 1 << 20,
	}
}
