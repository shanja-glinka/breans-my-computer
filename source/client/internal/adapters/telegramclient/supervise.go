package telegramclient

import (
	"context"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/gotd/td/telegram"

	"github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
)

const (
	// connectWait bounds how long a call waits for a connection that is coming up.
	connectWait = 30 * time.Second
	// restartMinDelay is the first pause before a connection that ended is tried again.
	restartMinDelay = time.Second
	// restartMaxDelay caps the pause between connection attempts.
	restartMaxDelay = 60 * time.Second
)

// dialFunc runs one connection attempt. It calls up with the connection once the session is ready, and returns
// when the attempt ends. The production dial is dialTelegram.
type dialFunc func(ctx context.Context, up func(*conn)) error

// link is one connection attempt. ready closes once cn is set; down closes when the attempt has ended, and err
// holds why. Each field is written before the channel that publishes it closes.
type link struct {
	ready chan struct{}
	down  chan struct{}
	cn    *conn
	err   error
}

// newLink returns an attempt that has not started.
func newLink() *link {
	return &link{ready: make(chan struct{}), down: make(chan struct{})}
}

// wait returns the connection of the attempt once it is up. An attempt that has ended returns
// orchestration.ErrTelegramUnavailable at once; a call never waits past ctx or connectWait.
func (lk *link) wait(ctx context.Context) (*conn, error) {
	select {
	case <-lk.down:
		return nil, lk.unavailable()
	default:
	}
	timer := time.NewTimer(connectWait)
	defer timer.Stop()
	select {
	case <-lk.ready:
		return lk.cn, nil
	case <-lk.down:
		return nil, lk.unavailable()
	case <-timer.C:
		return nil, fmt.Errorf("%w: connection is not up after %s", orchestration.ErrTelegramUnavailable, connectWait)
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// unavailable explains why an attempt ended.
func (lk *link) unavailable() error {
	if lk.err != nil {
		return fmt.Errorf("%w: connection stopped: %w", orchestration.ErrTelegramUnavailable, lk.err)
	}
	return fmt.Errorf("%w: connection stopped", orchestration.ErrTelegramUnavailable)
}

// session returns a live connection. The first call starts the supervisor. A connection that is down returns
// orchestration.ErrTelegramUnavailable at once; ctx bounds the wait for one that is coming up.
func (c *Client) session(ctx context.Context) (*conn, error) {
	if !c.configured {
		return nil, orchestration.ErrTelegramNotConfigured
	}
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return nil, orchestration.ErrTelegramClosed
	}
	if !c.started {
		c.started = true
		c.base, c.cancel = context.WithCancel(context.Background())
		c.supervised = make(chan struct{})
		c.cur = newLink()
		go c.supervise(c.base, c.cur, c.supervised)
	}
	lk := c.cur
	c.mu.Unlock()
	return lk.wait(ctx)
}

// supervise keeps a connection up until ctx ends. An attempt that ends is followed by a new one after a pause that
// starts at restartMin and doubles up to restartMax; an attempt that had come up resets the pause.
func (c *Client) supervise(ctx context.Context, lk *link, supervised chan struct{}) {
	defer close(supervised)
	pause := c.restartMin
	for {
		c.attempt(ctx, lk)
		if ctx.Err() != nil {
			return
		}
		select {
		case <-lk.ready:
			pause = c.restartMin
		default:
		}
		c.log.ErrorContext(ctx, "telegram connection stopped; restarting", slog.Any("error", lk.err), slog.Duration("retry_in", pause))
		timer := time.NewTimer(pause)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
		pause = min(pause*2, c.restartMax)
		lk = newLink()
		c.mu.Lock()
		c.cur = lk
		c.mu.Unlock()
	}
}

// attempt runs one connection attempt on lk and returns when it ends. The connection is published on lk before
// ready closes, so a caller that sees ready also sees cn.
func (c *Client) attempt(ctx context.Context, lk *link) {
	defer close(lk.down)
	var once sync.Once
	lk.err = c.dial(ctx, func(cn *conn) {
		once.Do(func() {
			lk.cn = cn
			close(lk.ready)
		})
	})
}

// dialTelegram is the production dial: one gotd client whose callback runs until ctx ends. gotd ends the callback's
// context when the connection fails, so the attempt ends and supervise starts a new one.
func (c *Client) dialTelegram(ctx context.Context, up func(*conn)) error {
	tgc := telegram.NewClient(c.apiID, c.apiHash, telegram.Options{
		SessionStorage: c.storage,
		UpdateHandler:  c.dispatcher,
		Middlewares:    []telegram.Middleware{floodWaitRetry(sleepContext)},
	})
	return tgc.Run(ctx, func(ctx context.Context) error {
		up(&conn{
			api:         tgc.API(),
			auth:        tgc.Auth(),
			qr:          tgc.QR(),
			logOut:      func(ctx context.Context) error { _, err := tgc.LogOut(ctx); return err },
			peers:       c.peers,
			now:         c.now,
			log:         c.log,
			maxUpload:   c.maxUpload,
			maxDownload: c.maxDownload,
		})
		<-ctx.Done()
		return nil
	})
}
