package hostworker

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workleasev1"
)

var (
	errLocalStale     = errors.New("local Work authority is stale")
	errLocalConflict  = errors.New("local Work identity conflicts")
	errLocalNotFound  = errors.New("local Work attempt not found")
	errLocalCapacity  = errors.New("local Work capacity is exhausted")
	errLocalUncertain = errors.New("local Work write is unresolved")
	errLocalDraining  = errors.New("local Work turn is finishing before its route closes")
)

// LocalWorkJournal atomically persists the protected broker's state.
type LocalWorkJournal interface {
	LoadLocalWork(context.Context) (json.RawMessage, error)
	SaveLocalWork(context.Context, json.RawMessage) error
}

type localWorkRecord struct {
	Offer        *workleasev1.StartRequest  `json:"offer,omitempty"`
	OfferDigest  string                     `json:"offerDigest,omitempty"`
	State        workleasev1.LocalState     `json:"state"`
	Cancel       *workleasev1.CancelRequest `json:"cancel,omitempty"`
	Host         workleasev1.HostScope      `json:"host"`
	NativeTurn   string                     `json:"nativeTurn,omitempty"`
	WriterClosed bool                       `json:"writerClosed,omitempty"`
	Debit        int64                      `json:"debit,omitempty"`
}

type localWorkClosure struct {
	Request workleasev1.Close      `json:"request"`
	Ack     *workleasev1.ClosedAck `json:"ack,omitempty"`
}

type localWorkSnapshot struct {
	Records map[string]localWorkRecord           `json:"records"`
	Fences  map[string]localWorkClosure          `json:"fences"`
	Reports map[string]workleasev1.AttemptReport `json:"reports"`
	Slots   map[string]localWorkSlot             `json:"slots"`
}

type localWorkSlot struct {
	LeaseID        string                `json:"leaseId"`
	Host           workleasev1.HostScope `json:"host"`
	Scope          workleasev1.WorkScope `json:"scope"`
	FrozenDigest   string                `json:"frozenDigest,omitempty"`
	CloseOperation string                `json:"closeOperation,omitempty"`
}

type localWorkLease struct {
	Lease    workleasev1.Lease
	Deadline time.Time
}

// LocalWorkLedger owns admission, reservations, Stop epochs and the physical
// outcome outbox. Only the protected writer can advance starting or running.
type LocalWorkLedger struct {
	mu      sync.Mutex
	journal LocalWorkJournal
	host    workleasev1.HostScope
	clock   func() time.Time
	state   localWorkSnapshot
	leases  map[string]localWorkLease
	changes chan struct{}
	fault   error
}

// NewLocalWorkLedger restores attempts and fences. Freshness is always empty
// on process startup, and a persisted write intent is never started again.
func NewLocalWorkLedger(ctx context.Context, journal LocalWorkJournal, host workleasev1.HostScope, clock func() time.Time) (*LocalWorkLedger, error) {
	if journal == nil || !host.Valid() || clock == nil {
		return nil, workleasev1.ErrInvalid
	}
	raw, err := journal.LoadLocalWork(ctx)
	if err != nil {
		return nil, err
	}
	state := localWorkSnapshot{
		Records: map[string]localWorkRecord{}, Fences: map[string]localWorkClosure{}, Reports: map[string]workleasev1.AttemptReport{}, Slots: map[string]localWorkSlot{},
	}
	if len(raw) != 0 {
		if err := json.Unmarshal(raw, &state); err != nil {
			return nil, err
		}
		if err := validateLocalSnapshot(state); err != nil {
			return nil, err
		}
	}
	return &LocalWorkLedger{
		journal: journal, host: host, clock: clock, state: state,
		leases: map[string]localWorkLease{}, changes: make(chan struct{}),
	}, nil
}

func validateLocalSnapshot(state localWorkSnapshot) error {
	if state.Records == nil || state.Fences == nil || state.Reports == nil || state.Slots == nil {
		return workleasev1.ErrInvalid
	}
	for id, r := range state.Records {
		if id != r.State.ExecutionRequestID || wire.CheckVersion(r.State.V) != nil || r.State.Validate() != nil ||
			!r.Host.Valid() || (r.Offer == nil && r.Cancel == nil) {
			return workleasev1.ErrInvalid
		}
		if r.Offer != nil {
			digest, err := workleasev1.DigestOf(r.Offer)
			if err != nil || digest != r.OfferDigest || r.Offer.Validate() != nil || r.Offer.Attempt != r.State.Attempt {
				return workleasev1.ErrInvalid
			}
		}
		if r.Cancel != nil && (r.Cancel.Validate() != nil || r.Cancel.Attempt != r.State.Attempt) {
			return workleasev1.ErrInvalid
		}
	}
	for id, fence := range state.Fences {
		if id != fence.Request.OperationID || fence.Request.Validate() != nil ||
			(fence.Ack != nil && !fence.Ack.Matches(fence.Request)) {
			return workleasev1.ErrInvalid
		}
	}
	for id, report := range state.Reports {
		r, ok := state.Records[id]
		if !ok || r.State.Terminal == nil || report.LeaseID != r.State.LeaseID || report.Debit != r.Debit {
			return workleasev1.ErrInvalid
		}
		digest, err := workleasev1.DigestOf(r.State.Terminal)
		if err != nil {
			return err
		}
		identity := workleasev1.ReportAck{
			LeaseID: report.LeaseID, ExecutionRequestID: id,
			ReportRevision: r.State.Terminal.ReportRevision, Digest: digest,
		}
		if !identity.Matches(report) {
			return workleasev1.ErrInvalid
		}
	}
	for id, slot := range state.Slots {
		if !workleasev1.ValidIDs(id, slot.LeaseID) || !slot.Scope.Valid() || !slot.Host.Valid() ||
			(slot.CloseOperation == "" || slot.FrozenDigest != "") && !workleasev1.ValidDigest(slot.FrozenDigest) {
			return workleasev1.ErrInvalid
		}
	}
	return nil
}

// ApplyLease installs only a verified exact sync result. The request's
// monotonic start bounds network latency inside the freshness window.
func (b *LocalWorkLedger) ApplyLease(req workleasev1.SyncRequest, res workleasev1.SyncResponse, slot string, sent time.Time, verify func(workleasev1.SyncResult) error) error {
	if req.Host != b.host || !res.Matches(req) || sent.IsZero() || verify == nil {
		return workleasev1.ErrInvalid
	}
	// A grant must never outrun a close in the same authenticated reply.
	b.mu.Lock()
	for _, fence := range res.Fences {
		closed, ok := b.state.Fences[fence.OperationID]
		if !ok || closed.Request != fence {
			delete(b.leases, leaseForSlot(b.leases, slot))
			b.mu.Unlock()
			return errLocalStale
		}
	}
	b.mu.Unlock()
	for _, result := range res.Results {
		if result.Target.ProducerSlotID == slot {
			return b.applyResult(result, sent, verify)
		}
	}
	return errLocalNotFound
}

func leaseForSlot(leases map[string]localWorkLease, slot string) string {
	for id, lease := range leases {
		if lease.Lease.ProducerSlotID == slot {
			return id
		}
	}
	return ""
}

func (b *LocalWorkLedger) applyResult(result workleasev1.SyncResult, sent time.Time, verify func(workleasev1.SyncResult) error) error {
	if err := verify(result); err != nil {
		return err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if result.Lease == nil {
		for id, known := range b.leases {
			if known.Lease.ProducerSlotID == result.Target.ProducerSlotID {
				delete(b.leases, id)
			}
		}
		return errLocalStale
	}
	l := *result.Lease
	now := b.clock()
	deadline := sent.Add(time.Duration(result.FreshnessMS) * time.Millisecond)
	if l.ExpiresAt.Before(deadline) {
		deadline = l.ExpiresAt
	}
	if sent.After(now) || l.IssuedAt.After(now) || !now.Before(deadline) {
		return errLocalStale
	}
	digest, err := workleasev1.DigestOf(l)
	if err != nil {
		return err
	}
	slot := localWorkSlot{LeaseID: l.LeaseID, Host: l.Host, Scope: l.Grant.Scope, FrozenDigest: digest}
	if old, ok := b.state.Slots[l.ProducerSlotID]; ok {
		if old.CloseOperation != "" {
			return errLocalStale
		}
		if slot != old {
			return errLocalConflict
		}
	} else {
		for _, other := range b.state.Slots {
			if other.LeaseID == l.LeaseID {
				return errLocalConflict
			}
		}
		next := b.copyLocalState()
		next.Slots[l.ProducerSlotID] = slot
		if err := b.commitLocalState(context.Background(), next); err != nil {
			return err
		}
	}
	if old, ok := b.leases[l.LeaseID]; ok && old.Deadline.After(deadline) {
		return errLocalStale
	}
	l.Participants, l.ResourceIDs = slices.Clone(l.Participants), slices.Clone(l.ResourceIDs)
	b.leases[l.LeaseID] = localWorkLease{Lease: l, Deadline: deadline}
	return nil
}

// Accept persists Start before any budget debit or native writer activity.
func (b *LocalWorkLedger) Accept(ctx context.Context, request workleasev1.StartRequest) (workleasev1.LocalState, error) {
	if wire.CheckVersion(request.V) != nil || request.Validate() != nil {
		return workleasev1.LocalState{}, workleasev1.ErrInvalid
	}
	digest, err := workleasev1.DigestOf(request)
	if err != nil {
		return workleasev1.LocalState{}, err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if old, ok := b.state.Records[request.ExecutionRequestID]; ok {
		if old.State.Attempt != request.Attempt || (old.Offer != nil && old.OfferDigest != digest) {
			return workleasev1.LocalState{}, errLocalConflict
		}
		return old.State, nil
	}
	lease, err := b.checkLocalStart(request)
	request.ResourceIDs = slices.Clone(request.ResourceIDs)
	r := localWorkRecord{
		Offer: &request, OfferDigest: digest, Host: b.host,
		State: workleasev1.LocalState{Header: wire.V1(), Attempt: request.Attempt, Version: 1, Stage: workleasev1.Accepted},
	}
	if err != nil {
		if fence, exists := b.blockedLocalInput(request, b.host); exists && fence.Policy == workleasev1.StopPolicy {
			r.State.Stage = workleasev1.StoppedBeforeStart
			r.State.Terminal = localNoSend(r, fence.OperationID, 1)
			return r.State, b.saveLocalRecord(ctx, r)
		}
		return workleasev1.LocalState{}, err
	}
	r.Host = lease.Lease.Host
	return r.State, b.saveLocalRecord(ctx, r)
}

func (b *LocalWorkLedger) checkLocalStart(request workleasev1.StartRequest) (localWorkLease, error) {
	l, ok := b.leases[request.LeaseID]
	if !ok || l.Lease.Grant != request.Grant || l.Lease.Host != b.host || request.Context.PrincipalID != b.host.PrincipalID ||
		!slices.Contains(l.Lease.Participants, request.Participant) || !b.clock().Before(l.Deadline) ||
		request.TokenCap > l.Lease.Budget.TokensPerTurn || !sameLocalResources(l.Lease.ResourceIDs, request.ResourceIDs) {
		return localWorkLease{}, errLocalStale
	}
	if _, closed := b.blockedLocalInput(request, b.host); closed {
		return localWorkLease{}, errLocalStale
	}
	return l, nil
}

func sameLocalResources(expected, offered []string) bool {
	a, b := slices.Clone(expected), slices.Clone(offered)
	slices.Sort(a)
	slices.Sort(b)
	return slices.Equal(a, b)
}

// BeginWrite records the debit and intent before any native spawn or stdin
// write. A prior intent, even on exact replay, never authorizes fresh I/O.
func (b *LocalWorkLedger) BeginWrite(ctx context.Context, request workleasev1.StatusRequest, writerGeneration int64, deadline time.Time) (workleasev1.WriteIntent, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	r, err := b.exactRecord(request)
	if err != nil {
		return workleasev1.WriteIntent{}, err
	}
	if b.fault != nil || r.Host != b.host || writerGeneration < 1 || r.State.Stage != workleasev1.Accepted || r.Cancel != nil || r.Offer == nil {
		return workleasev1.WriteIntent{}, errLocalStale
	}
	l, err := b.checkLocalStart(*r.Offer)
	if err != nil {
		return workleasev1.WriteIntent{}, err
	}
	used, parallel, debits, occupied := b.localSpend(r)
	budget := l.Lease.Budget
	if debits >= int64(budget.Turns) || parallel >= budget.Parallel || r.Offer.TokenCap > budget.Tokens-used || occupied {
		return workleasev1.WriteIntent{}, errLocalCapacity
	}
	if deadline.IsZero() || l.Deadline.Before(deadline) {
		deadline = l.Deadline
	}
	if !b.clock().Before(deadline) {
		return workleasev1.WriteIntent{}, errLocalStale
	}
	intent := workleasev1.WriteIntent{
		InputID: r.Offer.InputID, OperationID: r.State.ExecutionRequestID,
		WriterGeneration: writerGeneration, Deadline: deadline.UTC(), Digest: r.OfferDigest,
	}
	r.State.Stage, r.State.Intent = workleasev1.Starting, &intent
	r.State.Version++
	r.Debit = debits + 1
	return intent, b.saveLocalRecord(ctx, r)
}

func (b *LocalWorkLedger) localSpend(next localWorkRecord) (used int64, parallel int, debits int64, occupied bool) {
	for _, r := range b.state.Records {
		if r.Offer == nil || r.State.Intent == nil {
			continue
		}
		active := r.State.Terminal == nil || r.State.Terminal.EndState == workleasev1.OutcomeUnknown
		if active && slices.ContainsFunc(r.Offer.ResourceIDs, func(id string) bool { return slices.Contains(next.Offer.ResourceIDs, id) }) {
			occupied = true
		}
		if r.State.LeaseID != next.State.LeaseID {
			continue
		}
		debits = max(debits, r.Debit)
		if r.State.Terminal == nil || r.State.Terminal.EndState != workleasev1.NotStarted {
			used += r.Offer.TokenCap
		}
		if active {
			parallel++
		}
	}
	return used, parallel, debits, occupied
}

func (b *LocalWorkLedger) exactRecord(req workleasev1.StatusRequest) (localWorkRecord, error) {
	if wire.CheckVersion(req.V) != nil || req.Validate() != nil {
		return localWorkRecord{}, workleasev1.ErrInvalid
	}
	r, ok := b.state.Records[req.ExecutionRequestID]
	if !ok {
		return r, errLocalNotFound
	}
	if r.State.Attempt != req.Attempt {
		return r, errLocalConflict
	}
	return r, nil
}

// Status returns only an exact attempt and rejects a conflicting digest.
func (b *LocalWorkLedger) Status(_ context.Context, req workleasev1.StatusRequest) (workleasev1.LocalState, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	r, err := b.exactRecord(req)
	if err != nil {
		return workleasev1.LocalState{}, err
	}
	return r.State, nil
}

// WaitChanges observes the currently committed version without polling the journal.
func (b *LocalWorkLedger) WaitChanges(ctx context.Context, req workleasev1.WaitChangesRequest) (workleasev1.LocalState, error) {
	if req.Validate() != nil {
		return workleasev1.LocalState{}, workleasev1.ErrInvalid
	}
	timer := time.NewTimer(time.Duration(req.WaitMS) * time.Millisecond)
	defer timer.Stop()
	for {
		b.mu.Lock()
		r, err := b.exactRecord(req.StatusRequest)
		changed := b.changes
		b.mu.Unlock()
		if err != nil {
			return workleasev1.LocalState{}, err
		}
		if r.State.Version > req.AfterVersion {
			return r.State, nil
		}
		select {
		case <-ctx.Done():
			return workleasev1.LocalState{}, ctx.Err()
		case <-timer.C:
			return b.Status(ctx, req.StatusRequest)
		case <-changed:
		}
	}
}

func (b *LocalWorkLedger) saveLocalRecord(ctx context.Context, record localWorkRecord) error {
	next := b.copyLocalState()
	next.Records[record.State.ExecutionRequestID] = record
	return b.commitLocalState(ctx, next)
}

func (b *LocalWorkLedger) copyLocalState() localWorkSnapshot {
	return localWorkSnapshot{Records: maps.Clone(b.state.Records), Fences: maps.Clone(b.state.Fences), Reports: maps.Clone(b.state.Reports), Slots: maps.Clone(b.state.Slots)}
}

func (b *LocalWorkLedger) commitLocalState(ctx context.Context, next localWorkSnapshot) error {
	if b.fault != nil {
		return b.fault
	}
	raw, err := json.Marshal(next)
	if err != nil {
		return err
	}
	if err := b.journal.SaveLocalWork(ctx, raw); err != nil {
		// A refused fsync can follow a successful rename. Keep the writer closed
		// until the broker restarts and reads the durable version.
		b.fault = err
		return err
	}
	b.state = next
	close(b.changes)
	b.changes = make(chan struct{})
	return nil
}
