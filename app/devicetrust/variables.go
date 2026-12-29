package devicetrust

import (
	"context"
	"slices"
	"sync"
	"time"

	ws1 "github.com/shanja-glinka/agent-threads/services/main/internal/wire/worksessionv1"
)

const variableChallenge = "variables/v1"

func (b *Book) consume(text, device, purpose string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	c, ok := b.challenges[text]
	delete(b.challenges, text)
	return ok && c.purpose == purpose && c.device == device && b.cfg.Now().Before(c.until)
}

// VariableChallenge issues a challenge that cannot open a terminal or a full session.
func (b *Book) VariableChallenge(device string) (text, refusal string) {
	return b.challenge(device, variableChallenge)
}

// WithVariableDevice spends a challenge on first use and holds the approval lock
// while apply verifies the signature with the current public key and commits.
func (b *Book) WithVariableDevice(host, device, text string, apply func(publicKey string) string) string {
	if !b.consume(text, device, variableChallenge) || host != b.cfg.HostID {
		return ws1.DevicesRefusedChallenge
	}
	refusal := ws1.DevicesRefusedDevice
	err := b.locked(func(s *state, _ time.Time) error {
		for _, d := range s.Devices {
			if d.ID == device {
				refusal = apply(d.PublicKey)
				break
			}
		}
		return nil
	})
	if err != nil {
		return ws1.DevicesRefusedStore
	}
	return refusal
}

type variableRun struct {
	conversationID string
	until          time.Time
	cancel         context.CancelFunc
}

// WatchAccess registers a command before it receives any values. The check and
// registration are serialized with replacement of the signed grant.
func (b *Book) WatchAccess(conversationID string, until time.Time, cancel context.CancelFunc) func() {
	b.runsMu.Lock()
	defer b.runsMu.Unlock()
	if until.IsZero() || !until.Equal(b.AccessUntil(conversationID)) {
		cancel()
		return func() {}
	}
	if b.runs == nil {
		b.runs = make(map[*variableRun]struct{})
	}
	run := &variableRun{conversationID: conversationID, until: until, cancel: cancel}
	b.runs[run] = struct{}{}
	// A terminal command writes through a separate Book. Monitor the durable
	// grant independently of terminal launch and cleanup locks.
	stop, done := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		tick := time.NewTicker(250 * time.Millisecond)
		defer tick.Stop()
		for {
			select {
			case <-stop:
				return
			case <-tick.C:
				if b.AccessUntil(conversationID).Before(until) {
					cancel()
					return
				}
			}
		}
	}()
	return sync.OnceFunc(func() {
		close(stop)
		<-done
		b.runsMu.Lock()
		delete(b.runs, run)
		b.runsMu.Unlock()
	})
}

// saveGrants serializes the commit and notification with WatchAccess. A close,
// device removal or shorter grant stops the affected commands before the reply.
func (b *Book) saveGrants(s *state) error {
	b.runsMu.Lock()
	defer b.runsMu.Unlock()
	if err := b.save(s); err != nil {
		return err
	}
	for run := range b.runs {
		if !slices.ContainsFunc(s.Access, func(a access) bool {
			return a.ConversationID == run.conversationID && !a.Closed && !a.Until.Before(run.until)
		}) {
			run.cancel()
		}
	}
	return nil
}
