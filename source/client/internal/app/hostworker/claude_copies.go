package hostworker

import (
	"cmp"
	"context"
	"errors"
	"log/slog"
	"slices"
	"sync"
	"time"
)

// CredentialSyncer writes a session copy of the Claude login through the root launcher
// (`credential-sync`): oauth is {"claudeAiOauth": {...}} without the refresh token. An error with
// Busy() true is the launcher's exit 75 (Claude's storage lock is held): the write is tried again
// on the next tick.
type CredentialSyncer interface {
	CredentialSync(ctx context.Context, sessionRoot, cliFolder, principal string, oauth []byte) error
}

// ClaudeCopies is the registry of the live Claude CLI folders whose copy of the login the host
// keeps current (IMPL-059 B2b-2): work sessions and any turn that may outlive the access token's
// margin. A copy is seeded before launch and rewritten after every refresh and on every
// reconcile tick: the host's current login is written into every live folder, whatever the last
// write was, so a copy the session changed or deleted is repaired by the next tick.
//
// A write is tied to its registration. Each folder has a write lock; the write re-checks, under
// the registry lock and right before the launcher call, that the entry is still registered, not
// retired and not frozen, and unregistering (the untrack func), [ClaudeCopies.Retire] and
// [ClaudeCopies.Freeze] wait for a write in flight. So a session that stops and starts again on
// the same CLI path, or a login that is activated, is never overwritten by a write that was
// selected earlier.
type ClaudeCopies struct {
	// Sync writes the copies; Login reads the host's current login.
	Sync  CredentialSyncer
	Login ClaudeHostLogin
	Log   *slog.Logger
	// Now is the clock; nil means time.Now.
	Now func() time.Time

	mu      sync.Mutex
	entries map[*copyEntry]struct{}
	// frozen counts, per principal, the activations in progress: no copy of the principal is
	// written while the count is above zero.
	frozen map[string]int
}

type copyEntry struct {
	principal, root, cli string
	// write is held for the length of one write of this folder (the launcher call included).
	write sync.Mutex
	// retired is set (under ClaudeCopies.mu) when a new login was activated for the principal
	// while the run lived: the copy belongs to the old login, which is no longer refreshed, so it
	// is never rewritten.
	retired bool
}

func (c *ClaudeCopies) now() time.Time {
	if c.Now != nil {
		return c.Now()
	}
	return time.Now()
}

func (c *ClaudeCopies) logger() *slog.Logger {
	if c.Log != nil {
		return c.Log
	}
	return slog.New(slog.DiscardHandler)
}

// register adds e to the registry and returns the func that removes it. The func returns only
// after a write of e that is in flight has ended, so nothing registered later on the same path
// is written by this entry; it is safe to call twice.
func (c *ClaudeCopies) register(e *copyEntry) (untrack func()) {
	c.mu.Lock()
	if c.entries == nil {
		c.entries = map[*copyEntry]struct{}{}
	}
	c.entries[e] = struct{}{}
	c.mu.Unlock()
	return func() {
		c.mu.Lock()
		delete(c.entries, e)
		c.mu.Unlock()
		e.awaitWrite()
	}
}

// awaitWrite returns once a write of the folder that is in flight has ended.
func (e *copyEntry) awaitWrite() {
	e.write.Lock()
	e.write.Unlock() //nolint:gocritic,staticcheck // an empty critical section is the wait for a write in flight
}

// Seed writes the first copy of principal's login into the CLI folder cli of the session root
// root, before the run starts. The launch is refused with [ErrClaudeTokenShort] when the access
// token would not live for margin more: the caller adds the CLI's own self-refresh window
// ([ClaudeSelfRefreshWindow]) to the run's duration, so the margin is counted once. With track
// the folder joins the registry first and the seed goes through the guarded write (a tracked seed
// is refused with [ErrClaudeLoginChanging] while an activation of the principal is in progress),
// and the returned func removes it when the run ends; a short-lived
// turn passes false.
func (c *ClaudeCopies) Seed(ctx context.Context, principal, root, cli string, margin time.Duration, track bool) (untrack func(), err error) {
	if !track {
		copied, err := c.seedCopy(ctx, principal, margin)
		if err != nil {
			return nil, err
		}
		if err := c.Sync.CredentialSync(ctx, root, cli, principal, copied); err != nil {
			return nil, err
		}
		return func() {}, nil
	}
	// The entry is registered FIRST, under its own write lock, and the login is read and written
	// only after that, through the same guard as every later write (B2b-2 fix round 2, finding 2):
	// an activation that freezes the principal now waits for this write, and one that has begun
	// refuses the start. So the folder is never seeded with a login that an activation has already
	// retired, and the seed always carries the host's login as it is at the moment of the write.
	e := &copyEntry{principal: principal, root: root, cli: cli}
	e.write.Lock()
	untrack = c.register(e)
	defer e.write.Unlock()
	fail := func(err error) (func(), error) {
		c.mu.Lock()
		delete(c.entries, e)
		c.mu.Unlock()
		return nil, err
	}
	if !c.writable(e) {
		// An activation of the principal is in progress (or has just replaced the login under the
		// new entry): the start is refused, and a start a moment later reads the new login.
		return fail(ErrClaudeLoginChanging)
	}
	copied, err := c.seedCopy(ctx, principal, margin)
	if err != nil {
		return fail(err)
	}
	if err := c.Sync.CredentialSync(ctx, root, cli, principal, copied); err != nil {
		return fail(err)
	}
	return untrack, nil
}

// seedCopy reads the host's current login of principal and returns the session copy of it, or
// [ErrClaudeTokenShort] when the access token would not live for margin more.
func (c *ClaudeCopies) seedCopy(ctx context.Context, principal string, margin time.Duration) ([]byte, error) {
	raw, err := c.Login.ClaudeHostCredential(ctx, principal)
	if err != nil {
		return nil, err
	}
	f, err := parseOAuth(raw)
	if err != nil {
		return nil, err
	}
	if exp := f.expiresAt(); exp.IsZero() || exp.Sub(c.now()) < margin {
		return nil, ErrClaudeTokenShort
	}
	return ClaudeSessionCopy(raw)
}

// Adopt registers the CLI folder cli of a session that was started before this process, whose
// copy is not known to be current: the next reconcile writes it. The returned func removes it.
func (c *ClaudeCopies) Adopt(principal, root, cli string) (untrack func()) {
	return c.register(&copyEntry{principal: principal, root: root, cli: cli})
}

// AdoptClaudeCopy implements [ClaudeAdopter] for [Credentials].
func (c *Credentials) AdoptClaudeCopy(principal, root, cli string) (untrack func()) {
	if c.claude == nil {
		return func() {}
	}
	return c.claude.Adopt(principal, root, cli)
}

// ClaudeAdopter registers the Claude session a restarted host finds already running.
type ClaudeAdopter interface {
	AdoptClaudeCopy(principal, root, cli string) (untrack func())
}

// writable reports, under the registry lock, whether e may be written now.
func (c *ClaudeCopies) writable(e *copyEntry) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	_, live := c.entries[e]
	return live && !e.retired && c.frozen[e.principal] == 0
}

// Rewrite writes the host's current copy of principal's login into every live, writable folder of
// the principal. It is authoritative and idempotent: it does not depend on what an earlier write
// said (the credential-sync replaces only claudeAiOauth and keeps the session's own mcpOAuth), so
// a copy that the session deleted or changed is repaired by the next call. The login is read for
// each folder right before its write, never taken from an earlier read. A busy lock (75) leaves
// the folder as it is: the next call tries again. Other failures are logged with a fixed reason
// and also retried.
func (c *ClaudeCopies) Rewrite(ctx context.Context, principal string) {
	c.mu.Lock()
	var live []*copyEntry
	for e := range c.entries {
		if e.principal == principal {
			live = append(live, e)
		}
	}
	c.mu.Unlock()
	slices.SortFunc(live, func(a, b *copyEntry) int { return cmp.Compare(a.cli, b.cli) })
	for _, e := range live {
		c.write(ctx, e)
	}
}

// write rewrites one folder: under its write lock, it re-checks the registration and reads the
// current login, then calls the launcher.
func (c *ClaudeCopies) write(ctx context.Context, e *copyEntry) {
	e.write.Lock()
	defer e.write.Unlock()
	if !c.writable(e) {
		return
	}
	raw, err := c.Login.ClaudeHostCredential(ctx, e.principal)
	if err != nil {
		c.logger().WarnContext(ctx, "claude session copy not rewritten", event(EventClaudeCopyNotWritten), slog.String("principal", e.principal))
		return
	}
	copied, err := ClaudeSessionCopy(raw)
	if err != nil {
		c.logger().WarnContext(ctx, "claude session copy not rewritten", event(EventClaudeCopyNotWritten), slog.String("principal", e.principal))
		return
	}
	err = c.Sync.CredentialSync(ctx, e.root, e.cli, e.principal, copied)
	if busy, ok := errors.AsType[interface {
		error
		Busy() bool
	}](err); ok && busy.Busy() {
		return
	}
	if err != nil {
		c.logger().WarnContext(ctx, "claude session copy not rewritten", event(EventClaudeCopyNotWritten), slog.String("principal", e.principal))
	}
}

// waitWrites returns after every write of the principal's folders that was in flight has ended.
func (c *ClaudeCopies) waitWrites(principal string) {
	c.mu.Lock()
	var live []*copyEntry
	for e := range c.entries {
		if e.principal == principal {
			live = append(live, e)
		}
	}
	c.mu.Unlock()
	for _, e := range live {
		e.awaitWrite()
	}
}

// Freeze stops every write into the live folders of principal and waits for the writes in flight;
// the returned func lifts it. An activation holds it across the replacement of the login file,
// so that the new login is never written into a folder that runs on the old one.
func (c *ClaudeCopies) Freeze(principal string) (thaw func()) {
	c.mu.Lock()
	if c.frozen == nil {
		c.frozen = map[string]int{}
	}
	c.frozen[principal]++
	c.mu.Unlock()
	c.waitWrites(principal)
	var once sync.Once
	return func() {
		once.Do(func() {
			c.mu.Lock()
			defer c.mu.Unlock()
			c.frozen[principal]--
			if c.frozen[principal] <= 0 {
				delete(c.frozen, principal)
			}
		})
	}
}

// Retire marks the live folders of principal as belonging to a login that was just replaced
// (IMPL-059 B2b-2, item 4): they are not rewritten any more, their runs end with the token they
// hold (a turn in progress finishes; a work session is marked "restart", and its next launch
// seeds the new login), and each run that starts later takes a fresh entry. A write of such a
// folder that is already in flight ends before Retire returns. It reports the number of folders
// marked.
func (c *ClaudeCopies) Retire(ctx context.Context, principal string) int {
	c.mu.Lock()
	n := 0
	for e := range c.entries {
		if e.principal == principal && !e.retired {
			e.retired = true
			n++
		}
	}
	c.mu.Unlock()
	c.waitWrites(principal)
	if n > 0 {
		c.logger().WarnContext(ctx, "a new claude login was activated while sessions run on the old one: restart them", event(EventClaudeSessionsRestart), slog.String("principal", principal), slog.Int("count", n))
	}
	return n
}

// SeedClaudeCopy implements [ClaudeSeeder] for [Credentials]: the session copy of principal's
// host-held login is written into the CLI folder cli of the session root root. A principal without
// a login (its record has no version) takes none. The launch is refused with [ErrClaudeTokenShort]
// when the access token would not live for margin more.
func (c *Credentials) SeedClaudeCopy(ctx context.Context, principal, root, cli string, margin time.Duration, track bool) (untrack func(), err error) {
	if c.claude == nil {
		return nil, errors.New("claude login copies unavailable")
	}
	if version, err := c.Version(ctx, principal); err != nil || version == "" {
		return nil, ErrLoginMissing
	}
	return c.claude.Seed(ctx, principal, root, cli, margin, track)
}

// ClaudeSeeder is what a Claude run needs of [Credentials] after its CLI folder is made: the
// session copy of the host-held login, written through the launcher.
type ClaudeSeeder interface {
	SeedClaudeCopy(ctx context.Context, principal, root, cli string, margin time.Duration, track bool) (untrack func(), err error)
}

// WithClaudeCopies gives c the registry that seeds and keeps current the session copies of the
// Claude login. It returns c.
func (c *Credentials) WithClaudeCopies(copies *ClaudeCopies) *Credentials {
	c.claude = copies
	return c
}

// Live reports how many folders of principal the registry keeps current.
func (c *ClaudeCopies) Live(principal string) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	n := 0
	for e := range c.entries {
		if e.principal == principal {
			n++
		}
	}
	return n
}
