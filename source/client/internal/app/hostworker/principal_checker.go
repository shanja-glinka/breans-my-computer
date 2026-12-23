package hostworker

import (
	"cmp"
	"context"
	"log/slog"
	"slices"
	"sort"
	"sync"
	"time"

	orch "github.com/shanja-glinka/agent-threads/services/main/internal/domain/orchestration"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
)

// The login and limit check of the host's principals (IMPL-059 B12, D-92 item 9). Every five minutes,
// and a moment after a login is activated, the host reads each principal it has registered, all of
// them whether enabled or paused, and reports the raw outcome to the Orchestrator. The host only
// reports what it saw: it decides no exhaustion (that is the Orchestrator's one rule) and it
// excludes nothing.

const (
	// CheckInterval is how often the host reads all its principals.
	CheckInterval = 5 * time.Minute
	// CheckActivationGap is the least time between two reads of one principal that an activation asks for.
	CheckActivationGap = time.Minute
	// checkFirstAfter lets the host register its principals before the first report.
	checkFirstAfter = 15 * time.Second
	// checkRefusalsForExpiry is how many consecutive refusals of the provider make a login expired:
	// one is shown but may be a hiccup of the provider (M6).
	checkRefusalsForExpiry = 2
)

// CheckReader reads one registered principal ([Quota] implements it). maxAge is how old a cached
// reading of the same login version may be.
type CheckReader interface {
	Read(ctx context.Context, t CheckTarget, maxAge time.Duration) Reading
}

// refusal counts the consecutive refusals of one login by the provider.
type refusal struct {
	version string
	count   int
	// at is the reading last counted, so a cached reading is never counted twice.
	at time.Time
}

// PrincipalChecker runs the check schedule of a host (see the package comment above).
type PrincipalChecker struct {
	targets  []CheckTarget
	reader   CheckReader
	sink     ports.PrincipalCheckSink
	log      *slog.Logger
	now      func() time.Time
	interval time.Duration
	gap      time.Duration
	first    time.Duration
	wake     chan struct{}

	mu sync.Mutex // guards the fields below
	// last is when each principal was last read; pending is when a requested read is due.
	last    map[string]time.Time
	pending map[string]time.Time
	// requests counts the activations of each principal. A read keeps the count it started with, and
	// clears the principal's pending request only if no activation came while it ran: a request
	// that arrived during a read was not served by it.
	requests map[string]uint64
	// fresh marks the principals whose next read must not use a cached reading: an activation or a
	// refusal came after it was taken.
	fresh   map[string]bool
	refused map[string]refusal
	// grantRefused marks a Claude login whose refresh token the provider refused (invalid_grant), with
	// the version of that login ("" when none was ever known): the host cleared its record, and the
	// principal reads as expired under that version rather than as never signed in.
	grantRefused map[string]string
	// known is the last non-empty login version seen of each principal, kept so that a login that
	// went away is still reported under the version the Orchestrator knows.
	known map[string]string
}

// CheckTargetsOf lists the registered principals whose login and limits the host checks: every
// principal of a provider it can read (Codex, Claude), enabled or not. A principal of another
// provider (the fake stand's) is not a target.
func CheckTargetsOf(principals []ports.PrincipalInfo) []CheckTarget {
	var targets []CheckTarget
	for _, p := range principals {
		if p.Provider == quotaCodexID || p.Provider == quotaClaudeID {
			targets = append(targets, CheckTarget{ID: p.ID, Provider: p.Provider})
		}
	}
	return targets
}

// NewPrincipalChecker builds the schedule over the principals the host registered. Targets whose
// provider this host cannot read are skipped at each round, never reported. log may be nil.
func NewPrincipalChecker(targets []CheckTarget, reader CheckReader, sink ports.PrincipalCheckSink, log *slog.Logger) *PrincipalChecker {
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	sorted := slices.Clone(targets)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].ID < sorted[j].ID })
	return &PrincipalChecker{
		targets: sorted, reader: reader, sink: sink, log: log, now: time.Now,
		interval: CheckInterval, gap: CheckActivationGap, first: checkFirstAfter, wake: make(chan struct{}, 1),
		last: map[string]time.Time{}, pending: map[string]time.Time{}, requests: map[string]uint64{}, fresh: map[string]bool{}, refused: map[string]refusal{},
		grantRefused: map[string]string{}, known: map[string]string{},
	}
}

// Activated asks for a read of the principal after its login was activated, at once, or, if the
// principal was read less than [CheckActivationGap] ago, when the gap has passed. A principal that
// is not a target is ignored. version is the version of the activated login ("" if unknown): it
// becomes the version a login that goes away is reported under. It never blocks.
func (c *PrincipalChecker) Activated(principalID, version string) {
	if !slices.ContainsFunc(c.targets, func(t CheckTarget) bool { return t.ID == principalID }) {
		return
	}
	c.mu.Lock()
	now := c.now()
	due := now
	if last, ok := c.last[principalID]; ok && last.Add(c.gap).After(now) {
		due = last.Add(c.gap)
	}
	if version != "" {
		c.known[principalID] = version
	}
	// A new login replaces any refusal that was counted against the old one. A refusal of this very
	// login that was recorded before the activation was reported is kept.
	if refused, ok := c.grantRefused[principalID]; !ok || version == "" || refused != version {
		delete(c.grantRefused, principalID)
	}
	delete(c.refused, principalID)
	c.pending[principalID] = due
	c.requests[principalID]++
	c.fresh[principalID] = true
	c.mu.Unlock()
	select {
	case c.wake <- struct{}{}:
	default:
	}
}

// InvalidGrant records that the provider refused the refresh token of a Claude principal, so that
// its missing login reads as expired (H4). The refresher calls it. version is the version of the
// login that was refused; when the store does not name it, it is the last version seen of the
// principal. The login that is reported as expired is that one, not a later one.
//
// A read of the principal that is running began before the refusal and is dropped when it ends
// (see judge); the refusal asks for a read of its own, after the gap, so the expired login is
// reported promptly.
func (c *PrincipalChecker) InvalidGrant(principalID, version string) {
	c.mu.Lock()
	c.grantRefused[principalID] = cmp.Or(version, c.known[principalID])
	c.requests[principalID]++
	c.fresh[principalID] = true
	if slices.ContainsFunc(c.targets, func(t CheckTarget) bool { return t.ID == principalID }) {
		now := c.now()
		due := now
		if last, ok := c.last[principalID]; ok && last.Add(c.gap).After(now) {
			due = last.Add(c.gap)
		}
		c.pending[principalID] = due
	}
	c.mu.Unlock()
	select {
	case c.wake <- struct{}{}:
	default:
	}
}

// Run reports the principals until ctx ends: a first round shortly after start, then one every
// interval, and a round of the principals whose activation read has fallen due in between.
func (c *PrincipalChecker) Run(ctx context.Context) {
	nextRound := c.now().Add(c.first)
	for {
		wait := nextRound.Sub(c.now())
		if due, ok := c.nextDue(); ok {
			wait = min(wait, due.Sub(c.now()))
		}
		timer := time.NewTimer(max(wait, 0))
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-c.wake:
			timer.Stop()
			continue
		case <-timer.C:
		}
		if now := c.now(); !now.Before(nextRound) {
			c.Round(ctx, c.targets)
			nextRound = c.now().Add(c.interval)
		} else if due := c.takeDue(now); len(due) > 0 {
			c.Round(ctx, due)
		}
	}
}

// nextDue is the earliest requested read.
func (c *PrincipalChecker) nextDue() (time.Time, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	var first time.Time
	for _, due := range c.pending {
		if first.IsZero() || due.Before(first) {
			first = due
		}
	}
	return first, !first.IsZero()
}

// takeDue removes and returns the targets whose requested read is due at now.
func (c *PrincipalChecker) takeDue(now time.Time) []CheckTarget {
	c.mu.Lock()
	defer c.mu.Unlock()
	var due []CheckTarget
	for _, t := range c.targets {
		if at, ok := c.pending[t.ID]; ok && !at.After(now) {
			due = append(due, t)
			delete(c.pending, t.ID)
		}
	}
	return due
}

// Round reads the given targets one after the other and reports the results to the Orchestrator in
// batches of at most [orch.MaxCheckPrincipals]. A principal this host cannot read is left out.
func (c *PrincipalChecker) Round(ctx context.Context, targets []CheckTarget) {
	maxAge := c.interval - c.interval/10
	checks := make([]orch.PrincipalCheck, 0, len(targets))
	for _, t := range targets {
		if ctx.Err() != nil {
			return
		}
		c.mu.Lock()
		asked := c.requests[t.ID]
		age := maxAge
		if c.fresh[t.ID] {
			// A new login or a refusal asked for this read: a reading cached before it (with the
			// same read time) would be reported with a checked_at that is not newer than the last
			// one, and the Orchestrator would keep the older answer.
			age = 0
		}
		c.mu.Unlock()
		r := c.reader.Read(ctx, t, age)
		if r.Outcome == ReadNotConfigured {
			continue
		}
		if check, ok := c.judge(t, r, asked); ok {
			checks = append(checks, check)
		}
		c.mu.Lock()
		now := c.now()
		c.last[t.ID] = now
		if c.requests[t.ID] == asked {
			delete(c.pending, t.ID)
			delete(c.fresh, t.ID)
		} else if due, ok := c.pending[t.ID]; ok {
			// An activation came while this read ran: it was not served, so the request stays,
			// and the next read waits only the gap that follows this one.
			c.pending[t.ID] = laterOf(due, now.Add(c.gap))
		}
		c.mu.Unlock()
	}
	for batch := range slices.Chunk(checks, orch.MaxCheckPrincipals) {
		receipt, err := c.sink.ReportChecks(ctx, batch)
		if err != nil {
			if ctx.Err() == nil {
				c.log.WarnContext(ctx, "principal checks not delivered", slog.String(EventKey, EventPrincipalCheckNotSent),
					slog.String("reason", "send_failed"), slog.Int("count", len(batch)))
			}
			continue
		}
		for _, s := range receipt.Skipped {
			// A repeat of a stored or older check is no fault of the host (logging.md): DEBUG.
			level := slog.LevelWarn
			if s.Reason == orch.CheckSkipSuperseded {
				level = slog.LevelDebug
			}
			c.log.Log(ctx, level, "principal check skipped by the orchestrator", slog.String(EventKey, EventPrincipalCheckNotSent),
				slog.String("principal", s.PrincipalID), slog.String("reason", s.Reason))
		}
	}
}

// laterOf is the later of two times.
func laterOf(a, b time.Time) time.Time {
	if b.After(a) {
		return b
	}
	return a
}

// judge maps a reading to the status the host reports (H4).
func (c *PrincipalChecker) judge(t CheckTarget, r Reading, asked uint64) (orch.PrincipalCheck, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.requests[t.ID] != asked {
		// The login changed (activated, or refused by the provider) while this read ran: the read
		// began under an older login and says nothing about the newer one. It is dropped, and must
		// not touch what is known of the newer login; the request that came meanwhile is served next.
		return orch.PrincipalCheck{}, false
	}
	version := r.Version
	if version != "" {
		c.known[t.ID] = version
		// A refusal belongs to the login it was made for: another version has not been refused.
		if refused, ok := c.grantRefused[t.ID]; ok && refused != version {
			delete(c.grantRefused, t.ID)
		}
	}
	check := orch.PrincipalCheck{PrincipalID: t.ID, CredentialVersion: version, CheckedAt: r.ReadAt.UTC()}
	if r.Outcome != ReadAuthRefused {
		delete(c.refused, t.ID)
	}
	switch r.Outcome {
	case ReadOK:
		check.Status = orch.CheckValid
		check.Windows, check.WindowsTruncated = prioritizeWindows(t.Provider, r.Windows)
	case ReadNoLogin:
		// The login went away after the Orchestrator learned its version: report that version.
		check.CredentialVersion = cmp.Or(version, c.known[t.ID])
		check.Status = orch.CheckNoLogin
		if refused, ok := c.grantRefused[t.ID]; ok {
			// The refresh was refused for one login, and the cleared record no longer names it: it is
			// that login that expired, whatever version the reading found.
			check.Status, check.Code = orch.CheckExpired, CodeInvalidGrant
			check.CredentialVersion = cmp.Or(refused, check.CredentialVersion)
		}
	case ReadAuthRefused:
		f := c.refused[t.ID]
		if f.version != version {
			f = refusal{version: version}
		}
		if !f.at.Equal(r.ReadAt) {
			f.count++
			f.at = r.ReadAt
		}
		c.refused[t.ID] = f
		check.Code = CodeAuthRefused
		// One refusal is shown but excludes nothing; two in a row make the login expired.
		check.Status = orch.CheckError
		if f.count >= checkRefusalsForExpiry {
			check.Status = orch.CheckExpired
		}
	default:
		check.Status, check.Code = orch.CheckError, r.Code
		if check.Code == "" {
			check.Code = CodeProviderFailed
		}
	}
	return check, true
}

// prioritizeWindows keeps at most [orch.MaxCheckWindows] windows, those the exhaustion rule reads
// first, and tells whether any were cut.
func prioritizeWindows(provider string, windows []orch.CheckWindow) ([]orch.CheckWindow, bool) {
	out := slices.Clone(windows)
	shared := func(id string) bool {
		switch provider {
		case quotaClaudeID:
			return id == "five_hour" || id == "seven_day"
		case quotaCodexID:
			return id == "codex/primary" || id == "codex/secondary"
		}
		return false
	}
	sort.SliceStable(out, func(i, j int) bool { return shared(out[i].ID) && !shared(out[j].ID) })
	if len(out) > orch.MaxCheckWindows {
		return out[:orch.MaxCheckWindows], true
	}
	return out, false
}
