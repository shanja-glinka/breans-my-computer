package telegramclient

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gotd/td/bin"

	"github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
)

// fastRestart makes the supervisor retry within a few milliseconds.
func fastRestart(c *Client, pause time.Duration) {
	c.restartMin, c.restartMax = pause, 4*pause
}

// idleConn is a connection for tests that never call Telegram.
func idleConn() *conn {
	return newTestConn(func(bin.Encoder, bin.Decoder) error { return errors.New("no call expected") })
}

// waitSession calls session until it returns a connection, and fails the test when limit passes first.
func waitSession(t *testing.T, c *Client, limit time.Duration) *conn {
	t.Helper()
	deadline := time.Now().Add(limit)
	for {
		cn, err := c.session(context.Background())
		if err == nil {
			return cn
		}
		if !errors.Is(err, orchestration.ErrTelegramUnavailable) || time.Now().After(deadline) {
			t.Fatalf("session: %v", err)
		}
		time.Sleep(time.Millisecond)
	}
}

func TestSupervisorRestartsAfterFailedRun(t *testing.T) {
	c, _ := newConfiguredClient(t)
	fastRestart(c, time.Millisecond)
	var attempts atomic.Int32
	c.dial = func(ctx context.Context, up func(*conn)) error {
		if attempts.Add(1) == 1 {
			return errors.New("fatal connection error")
		}
		up(idleConn())
		<-ctx.Done()
		return nil
	}
	// The first attempt fails before it is up, so the first call sees the connection down at once.
	if _, err := c.session(context.Background()); !errors.Is(err, orchestration.ErrTelegramUnavailable) {
		t.Fatalf("first call: want ErrTelegramUnavailable, got %v", err)
	}
	waitSession(t, c, 5*time.Second)
	if got := attempts.Load(); got != 2 {
		t.Fatalf("attempts = %d, want 2", got)
	}
	if err := c.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
}

func TestSupervisorReplacesADroppedConnection(t *testing.T) {
	c, _ := newConfiguredClient(t)
	fastRestart(c, 200*time.Millisecond)
	drop := make(chan struct{})
	var attempts atomic.Int32
	c.dial = func(ctx context.Context, up func(*conn)) error {
		n := attempts.Add(1)
		up(idleConn())
		if n == 1 {
			select {
			case <-drop:
				return errors.New("connection reset by peer")
			case <-ctx.Done():
				return nil
			}
		}
		<-ctx.Done()
		return nil
	}
	if _, err := c.session(context.Background()); err != nil {
		t.Fatalf("first connection: %v", err)
	}
	close(drop)
	// The dropped connection waits out its pause, and calls in that time get ErrTelegramUnavailable at once.
	deadline := time.Now().Add(5 * time.Second)
	for {
		_, err := c.session(context.Background())
		if errors.Is(err, orchestration.ErrTelegramUnavailable) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the dropped connection was never reported as unavailable")
		}
		time.Sleep(time.Millisecond)
	}
	waitSession(t, c, 5*time.Second)
	if got := attempts.Load(); got != 2 {
		t.Fatalf("attempts = %d, want 2", got)
	}
	if err := c.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
}

func TestSessionWaitHonorsContextDeadline(t *testing.T) {
	c, _ := newConfiguredClient(t)
	c.dial = func(ctx context.Context, _ func(*conn)) error {
		<-ctx.Done()
		return ctx.Err()
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if _, err := c.session(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("want DeadlineExceeded, got %v", err)
	}
	if err := c.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
}
