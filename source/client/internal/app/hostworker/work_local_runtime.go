package hostworker

import (
	"context"
	"crypto/ed25519"
	"errors"
	"log/slog"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workconvv1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workleasev1"
)

// LocalLeaseLink is the host's signed route to the Orchestrator relay of Core's lease authority.
type LocalLeaseLink interface {
	SyncWorkLease(context.Context, workleasev1.SyncRequest) (workleasev1.SyncResponse, error)
	SettleWorkLease(context.Context, workleasev1.SettleRequest) (workleasev1.SettleResponse, error)
}

// LocalTurn is one accepted local attempt handed to the protected writer after its WriteIntent was committed.
type LocalTurn struct {
	Request workleasev1.StartRequest
	Intent  workleasev1.WriteIntent
	// NativeTurn returns the provider's native turn identity the protected writer recorded, or "" while it is not known.
	NativeTurn func() string
	// Running records the provider's native turn identity once the writer captured it.
	Running func(nativeID string) error
	// Final returns the semantic final action the turn committed in the work core and its digest, or nil while none is
	// known. Nil Final means none is known: a completed turn is then reported without a final action.
	Final func() (*workleasev1.ActionKey, string)
}

// LocalTurnRunner runs one local attempt and returns its typed terminal. It never starts the provider after its
// context ends; an outcome it cannot prove is returned as OutcomeUnknown, never as not started.
type LocalTurnRunner interface {
	RunLocalTurn(ctx context.Context, turn LocalTurn) (workleasev1.LocalTerminalV1, error)
}

const (
	// localSyncEvery refreshes active leases well inside the 10-second freshness window (IMPL-083 phase 4 §4.2 item 1).
	localSyncEvery = 3 * time.Second
	// localTargetIdle drops a Work from the refresh set after this long without a lease request or start.
	localTargetIdle = 10 * time.Minute
	// localTurnLimit bounds one local turn's writer deadline when the lease allows longer.
	localTurnLimit = 30 * time.Minute
)

type localTarget struct {
	target   workleasev1.SyncTarget
	lastUsed time.Time
}

// LocalWorkRuntime keeps the leases of the Works this broker serves fresh, starts accepted attempts on the protected
// writer, closes writers on Core's fences and settles terminal reports. It is the only caller of the ledger's
// write-side methods.
type LocalWorkRuntime struct {
	ledger *LocalWorkLedger
	link   LocalLeaseLink
	key    ed25519.PublicKey
	runner LocalTurnRunner
	newID  func() (string, error)
	clock  func() time.Time
	log    *slog.Logger

	mu      sync.Mutex
	targets map[workleasev1.WorkScope]*localTarget
	running map[string]context.CancelFunc
	closed  []workleasev1.ClosedAck
	// draining names the Works whose route waits for a running turn: Core repeats their fence only to a request that names them.
	draining map[workleasev1.WorkScope]bool
	// ledgers are the closed leases whose complete account Core has not acknowledged; the next route opens only after it.
	ledgers map[string]workleasev1.ProducerCloseAck
	finals  *LocalFinals
}

// NewLocalWorkRuntime wires the ledger to the lease link and the writer. Every argument is required: a missing key
// would accept unsigned leases, so it refuses to build instead.
func NewLocalWorkRuntime(ledger *LocalWorkLedger, link LocalLeaseLink, key ed25519.PublicKey, runner LocalTurnRunner, newID func() (string, error), log *slog.Logger) (*LocalWorkRuntime, error) {
	if ledger == nil || link == nil || len(key) != ed25519.PublicKeySize || runner == nil || newID == nil || log == nil {
		return nil, workleasev1.ErrInvalid
	}
	return &LocalWorkRuntime{
		ledger: ledger, link: link, key: key, runner: runner, newID: newID, clock: ledger.clock, log: log,
		targets: map[workleasev1.WorkScope]*localTarget{}, running: map[string]context.CancelFunc{},
		draining: map[workleasev1.WorkScope]bool{}, ledgers: map[string]workleasev1.ProducerCloseAck{},
	}, nil
}

// LocalFinals keeps the semantic final action each local attempt committed in the work core (IMPL-083 phase 4 §4.6). The action adapter
// records a final the core accepted; the turn reads it once its provider ends, so the terminal names the same action. It holds
// no text, and a restart loses it: the core's receipt stays the record of the action.
type LocalFinals struct {
	mu     sync.Mutex
	finals map[string]localFinal
}

// localFinal is the accepted final of one attempt: its action key and the digest of what it made visible.
type localFinal struct {
	key    workleasev1.ActionKey
	digest string
}

// NewLocalFinals returns an empty record of final actions.
func NewLocalFinals() *LocalFinals {
	return &LocalFinals{finals: map[string]localFinal{}}
}

// Record keeps the final of one attempt. Repeating the same action and digest changes nothing; a different action of an attempt whose
// final is already recorded is refused, because the semantic step of an attempt is closed once.
func (f *LocalFinals) Record(execution string, key workleasev1.ActionKey, digest string) error {
	if !workleasev1.ValidIDs(execution) || !key.Valid() || key.ExecutionRequestID != execution || !workleasev1.ValidDigest(digest) {
		return workleasev1.ErrInvalid
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if prev, ok := f.finals[execution]; ok {
		if prev.key == key && prev.digest == digest {
			return nil
		}
		return workleasev1.ErrInvalid
	}
	f.finals[execution] = localFinal{key: key, digest: digest}
	return nil
}

// Final returns the reader of one attempt's final, as LocalTurn.Final expects it: the recorded key and digest, or nil while none is recorded.
func (f *LocalFinals) Final(execution string) func() (*workleasev1.ActionKey, string) {
	return func() (*workleasev1.ActionKey, string) {
		f.mu.Lock()
		defer f.mu.Unlock()
		prev, ok := f.finals[execution]
		if !ok {
			return nil, ""
		}
		key := prev.key
		return &key, prev.digest
	}
}

// WithFinals gives the runtime the record its turns read their final from. It must be called before the first Accept; a runtime
// without one starts every turn with no final, which a completed provider turn reports as outcome unknown.
func (r *LocalWorkRuntime) WithFinals(f *LocalFinals) *LocalWorkRuntime {
	r.finals = f
	return r
}

// Host is the scope this runtime's broker instance presents.
func (r *LocalWorkRuntime) Host() workleasev1.HostScope { return r.ledger.host }

// Lease returns a fresh verified lease of the Work, syncing once when none is held. Workcore asks for it before it
// reserves a local Start.
func (r *LocalWorkRuntime) Lease(ctx context.Context, scope workleasev1.WorkScope) (workleasev1.Lease, error) {
	if !scope.Valid() {
		return workleasev1.Lease{}, workleasev1.ErrInvalid
	}
	if l, ok := r.freshLease(scope); ok {
		r.touch(scope)
		return l, nil
	}
	t, err := r.ensureTarget(scope)
	if err != nil {
		return workleasev1.Lease{}, err
	}
	if err := r.sync(ctx, []workleasev1.SyncTarget{t}); err != nil {
		return workleasev1.Lease{}, err
	}
	if l, ok := r.freshLease(scope); ok {
		return l, nil
	}
	return workleasev1.Lease{}, errLocalStale
}

func (r *LocalWorkRuntime) freshLease(scope workleasev1.WorkScope) (workleasev1.Lease, bool) {
	r.ledger.mu.Lock()
	defer r.ledger.mu.Unlock()
	now := r.ledger.clock()
	for _, l := range r.ledger.leases {
		if l.Lease.Grant.Scope == scope && l.Lease.Host == r.ledger.host && now.Add(time.Second).Before(l.Deadline) {
			return l.Lease, true
		}
	}
	return workleasev1.Lease{}, false
}

func (r *LocalWorkRuntime) ensureTarget(scope workleasev1.WorkScope) (workleasev1.SyncTarget, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if t, ok := r.targets[scope]; ok {
		t.lastUsed = r.clock()
		return t.target, nil
	}
	// A slot belongs to this broker instance: a restart opens a new slot, and the old one is settled by its reports.
	slot, err := r.newID()
	if err != nil {
		return workleasev1.SyncTarget{}, err
	}
	t := workleasev1.SyncTarget{Scope: scope, ProducerSlotID: slot}
	r.targets[scope] = &localTarget{target: t, lastUsed: r.clock()}
	return t, nil
}

func (r *LocalWorkRuntime) touch(scope workleasev1.WorkScope) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if t, ok := r.targets[scope]; ok {
		t.lastUsed = r.clock()
	}
}

// Accept records the offer and starts it on the writer when the ledger accepted it now. A replayed offer only reads.
func (r *LocalWorkRuntime) Accept(ctx context.Context, req workleasev1.StartRequest) (workleasev1.LocalState, string, error) {
	state, err := r.ledger.Accept(ctx, req)
	if err != nil {
		return workleasev1.LocalState{}, "", err
	}
	r.touch(req.Scope)
	if state.Stage == workleasev1.Accepted {
		r.start(req)
	}
	return state, r.ledger.nativeTurnOf(req.ExecutionRequestID), nil
}

// Status reads one exact attempt with its native turn.
func (r *LocalWorkRuntime) Status(ctx context.Context, req workleasev1.StatusRequest) (workleasev1.LocalState, string, error) {
	state, err := r.ledger.Status(ctx, req)
	if err != nil {
		return workleasev1.LocalState{}, "", err
	}
	return state, r.ledger.nativeTurnOf(req.ExecutionRequestID), nil
}

// WaitChanges waits for a newer version of one attempt.
func (r *LocalWorkRuntime) WaitChanges(ctx context.Context, req workleasev1.WaitChangesRequest) (workleasev1.LocalState, string, error) {
	state, err := r.ledger.WaitChanges(ctx, req)
	if err != nil {
		return workleasev1.LocalState{}, "", err
	}
	return state, r.ledger.nativeTurnOf(req.ExecutionRequestID), nil
}

// Cancel commits the cancel fence first and then stops the attempt's writer, if it runs.
func (r *LocalWorkRuntime) Cancel(ctx context.Context, req workleasev1.CancelRequest) (workleasev1.CancelResponse, error) {
	out, err := r.ledger.BeginCancel(ctx, req)
	if err != nil {
		return workleasev1.CancelResponse{}, err
	}
	r.mu.Lock()
	stop := r.running[req.ExecutionRequestID]
	r.mu.Unlock()
	if stop != nil {
		stop()
	}
	return out, nil
}

// start runs one accepted attempt once per process: the ledger's Starting stage refuses a second BeginWrite.
func (r *LocalWorkRuntime) start(req workleasev1.StartRequest) {
	r.mu.Lock()
	if _, ok := r.running[req.ExecutionRequestID]; ok {
		r.mu.Unlock()
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	r.running[req.ExecutionRequestID] = cancel
	r.mu.Unlock()
	go func() {
		defer func() {
			cancel()
			r.mu.Lock()
			delete(r.running, req.ExecutionRequestID)
			r.mu.Unlock()
		}()
		r.run(ctx, req)
	}()
}

func (r *LocalWorkRuntime) run(ctx context.Context, req workleasev1.StartRequest) {
	status := workleasev1.StatusRequest{Header: wire.V1(), Attempt: req.Attempt, LocalVersion: req.LocalVersion}
	intent, err := r.ledger.BeginWrite(ctx, status, 1, r.clock().Add(localTurnLimit))
	if err != nil {
		// Capacity, a fence or a stale lease leave the attempt accepted and unwritten; Workcore sees it and decides.
		r.log.WarnContext(ctx, "local work attempt not started", slog.String("execution", req.ExecutionRequestID), slog.String("reason", localReason(err)))
		return
	}
	turn := LocalTurn{
		Request: req, Intent: intent,
		Running:    func(nativeID string) error { return r.ledger.MarkRunning(context.WithoutCancel(ctx), status, nativeID) },
		NativeTurn: func() string { return r.ledger.nativeTurnOf(req.ExecutionRequestID) },
	}
	if r.finals != nil {
		turn.Final = r.finals.Final(req.ExecutionRequestID)
	}
	terminal, err := r.runner.RunLocalTurn(ctx, turn)
	if err != nil {
		r.log.WarnContext(ctx, "local work turn failed", slog.String("execution", req.ExecutionRequestID), slog.Any("error", err))
		return
	}
	if err := r.ledger.RecordTerminal(context.WithoutCancel(ctx), status, terminal); err != nil {
		r.log.WarnContext(ctx, "local work terminal not recorded", slog.String("execution", req.ExecutionRequestID), slog.Any("error", err))
	}
	r.settle(context.WithoutCancel(ctx))
}

// LocalErrorKind names the class of a local ledger error for the lane adapter: "stale", "conflict", "not_found",
// "capacity", or "" for any other error (a store failure or an invalid request, which the caller maps itself).
func LocalErrorKind(err error) string {
	if k := localReason(err); k != "store" {
		return k
	}
	return ""
}

func localReason(err error) string {
	switch {
	case errors.Is(err, errLocalCapacity):
		return "capacity"
	case errors.Is(err, errLocalStale):
		return "stale"
	case errors.Is(err, errLocalConflict):
		return "conflict"
	case errors.Is(err, errLocalNotFound):
		return "not_found"
	default:
		return "store"
	}
}

// Run refreshes the active leases and settles reports until ctx ends.
func (r *LocalWorkRuntime) Run(ctx context.Context) {
	tick := time.NewTicker(localSyncEvery)
	defer tick.Stop()
	for {
		if targets := r.activeTargets(); len(targets) > 0 || r.pendingClosed() {
			if err := r.sync(ctx, targets); err != nil && ctx.Err() == nil {
				r.log.WarnContext(ctx, "local lease sync failed", slog.Any("error", err))
			}
		}
		r.settle(ctx)
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

func (r *LocalWorkRuntime) activeTargets() []workleasev1.SyncTarget {
	r.mu.Lock()
	defer r.mu.Unlock()
	now := r.clock()
	out := make([]workleasev1.SyncTarget, 0, len(r.targets))
	for scope, t := range r.targets {
		if now.Sub(t.lastUsed) > localTargetIdle && len(r.running) == 0 && !r.draining[scope] {
			delete(r.targets, scope)
			continue
		}
		out = append(out, t.target)
		if len(out) == workleasev1.MaxBatch {
			break
		}
	}
	return out
}

func (r *LocalWorkRuntime) pendingClosed() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.closed) > 0
}

// sync sends one signed sync, applies Core's writer fences before any lease of the same reply and installs each
// verified result. The close ACKs it reports are dropped only after Core echoed their receipts.
func (r *LocalWorkRuntime) sync(ctx context.Context, targets []workleasev1.SyncTarget) error {
	op, err := r.newID()
	if err != nil {
		return err
	}
	r.mu.Lock()
	closed := append([]workleasev1.ClosedAck(nil), r.closed[:min(len(r.closed), workleasev1.MaxBatch)]...)
	r.mu.Unlock()
	req := workleasev1.SyncRequest{Header: wire.V1(), OperationID: op, Host: r.ledger.host, Targets: targets, Closed: closed}
	if req.Targets == nil {
		req.Targets = []workleasev1.SyncTarget{}
	}
	if req.Closed == nil {
		req.Closed = []workleasev1.ClosedAck{}
	}
	if err := req.Validate(); err != nil {
		return err
	}
	sent := r.clock()
	res, err := r.link.SyncWorkLease(ctx, req)
	if err != nil {
		return err
	}
	if !res.Matches(req) {
		return workleasev1.ErrInvalid
	}
	r.dropReported(res.Closed)
	for _, fence := range res.Fences {
		if err := r.close(ctx, fence); err != nil {
			return err
		}
	}
	var failed error
	for _, t := range targets {
		err := r.ledger.ApplyLease(req, res, t.ProducerSlotID, sent, func(result workleasev1.SyncResult) error {
			return r.verify(req, result)
		})
		if err != nil && !errors.Is(err, errLocalStale) && !errors.Is(err, errLocalNotFound) {
			failed = errors.Join(failed, err)
		}
	}
	return failed
}

// close applies one fence of Core. The fence of a route names the lease it ends: its complete account follows the closed writers, and
// Core opens the next route of the Work only with both.
func (r *LocalWorkRuntime) close(ctx context.Context, fence workleasev1.Close) error {
	var producer *workleasev1.ProducerCloseAck
	ack, err := workleasev1.ClosedAck{}, error(nil)
	if request, ok := r.ledger.routeProducer(fence); ok {
		var closed workleasev1.ProducerCloseAck
		closed, err = r.ledger.CloseProducer(ctx, request, r.closeWriters)
		ack, producer = closed.ClosedAck, &closed
	} else {
		ack, err = r.ledger.CloseWriter(ctx, fence, r.closeWriters)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if errors.Is(err, errLocalDraining) {
		// The fence is committed and refuses new input; Core repeats it, and a later sync reports it after the turn.
		r.draining[fence.Scope] = true
		return nil
	}
	if err != nil {
		return err
	}
	delete(r.draining, fence.Scope)
	r.closed = append(r.closed, ack)
	if producer != nil {
		r.ledgers[producer.LeaseID] = *producer
	}
	return nil
}

// verify checks Core's signatures over the lease, its route grant and the exact freshness window of this sync.
func (r *LocalWorkRuntime) verify(req workleasev1.SyncRequest, result workleasev1.SyncResult) error {
	if result.Lease == nil {
		return nil // a refusal or closing result carries no authority to verify; the ledger drops the slot's lease
	}
	l := *result.Lease
	if l.Host != req.Host || l.ProducerSlotID != result.Target.ProducerSlotID || l.Grant.Scope != result.Target.Scope {
		return workleasev1.ErrInvalid
	}
	if !workleasev1.VerifyLease(r.key, l) {
		return workleasev1.ErrInvalid
	}
	claim, ok := result.Freshness(req.OperationID, req.Host)
	if !ok || !workleasev1.VerifyProof(r.key, workleasev1.ProofFreshness, claim, result.FreshnessProof) {
		return workleasev1.ErrInvalid
	}
	return nil
}

func (r *LocalWorkRuntime) dropReported(receipts []workleasev1.ClosedReceipt) {
	if len(receipts) == 0 {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	kept := r.closed[:0]
	for _, ack := range r.closed {
		done := false
		for _, receipt := range receipts {
			if receipt.OperationID == ack.OperationID && receipt.Digest == ack.Digest {
				done = true
				break
			}
		}
		if !done {
			kept = append(kept, ack)
		}
	}
	r.closed = kept
}

// closeWriters stops the running writers of the fenced attempts and reports them closed only after their runs ended. The writers of a
// draining close are left to finish: errLocalDraining says that one still runs.
func (r *LocalWorkRuntime) closeWriters(ctx context.Context, fence workleasev1.Close, pending []workleasev1.LocalState) ([]string, error) {
	if fence.Drains() && r.runsAny(pending) {
		return nil, errLocalDraining
	}
	writers := make([]string, 0, len(pending))
	for _, state := range pending {
		r.mu.Lock()
		stop := r.running[state.ExecutionRequestID]
		r.mu.Unlock()
		if stop != nil {
			stop()
		}
		for {
			r.mu.Lock()
			_, live := r.running[state.ExecutionRequestID]
			r.mu.Unlock()
			if !live {
				break
			}
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(50 * time.Millisecond):
			}
		}
		writers = append(writers, state.ExecutionRequestID)
	}
	return writers, nil
}

func (r *LocalWorkRuntime) runsAny(attempts []workleasev1.LocalState) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.ContainsFunc(attempts, func(s workleasev1.LocalState) bool {
		_, live := r.running[s.ExecutionRequestID]
		return live
	})
}

// settle reports the pending terminal reports of this broker's scope and the accounts of its closed leases, and removes the ones Core
// acknowledged.
func (r *LocalWorkRuntime) settle(ctx context.Context) {
	reports, closes := r.ledger.PendingReports(r.ledger.host), r.pendingLedgers(ctx)
	if len(reports) == 0 && len(closes) == 0 {
		return
	}
	op, err := r.newID()
	if err != nil {
		return
	}
	req := workleasev1.SettleRequest{Header: wire.V1(), OperationID: op, Host: r.ledger.host, Reports: reports, Closes: closes}
	res, err := r.link.SettleWorkLease(ctx, req)
	if err != nil {
		if ctx.Err() == nil {
			r.log.WarnContext(ctx, "local work settlement failed", slog.Any("error", err))
		}
		return
	}
	if err := r.ledger.AckReports(ctx, req, res); err != nil {
		r.log.WarnContext(ctx, "local work settlement not recorded", slog.Any("error", err))
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, ack := range res.Closes {
		delete(r.ledgers, ack.LeaseID)
	}
}

// pendingLedgers returns the complete accounts of the closed leases. A lease with an attempt that has no terminal yet waits.
func (r *LocalWorkRuntime) pendingLedgers(ctx context.Context) []workleasev1.LeaseClose {
	r.mu.Lock()
	acks := slices.Collect(maps.Values(r.ledgers))
	r.mu.Unlock()
	out := make([]workleasev1.LeaseClose, 0, min(len(acks), workleasev1.MaxBatch))
	for _, ack := range acks {
		if len(out) == workleasev1.MaxBatch {
			break
		}
		ledger, err := r.ledger.LeaseClose(ack)
		switch {
		case err == nil:
			out = append(out, ledger)
		case !errors.Is(err, errLocalUncertain):
			r.log.WarnContext(ctx, "local work lease not accounted", slog.String("lease", ack.LeaseID), slog.Any("error", err))
		}
	}
	return out
}

// AssistantActClient sends one representative action of a local attempt to the work core in its compact form (IMPL-083 phase 4 L6).
// *workapi.Client has this method.
type AssistantActClient interface {
	AssistantAct(ctx context.Context, act workconvv1.ActCall) (workconvv1.ActReceipt, error)
}

// LocalAssistantActs relays the actions of a local attempt to the work core. It offers only the tools its frozen manifest names, and it
// records the final the core applied for a visible say or ask, so the terminal of the attempt names the same action (IMPL-083 phase 4 §4.6).
type LocalAssistantActs struct {
	client AssistantActClient
	finals *LocalFinals
	github bool
}

// WithGitHub includes the transient read beside the signed manifest's representative actions.
func (a *LocalAssistantActs) WithGitHub() *LocalAssistantActs {
	a.github = true
	return a
}

func (a *LocalAssistantActs) toolNames(manifest []string) []string {
	names := slices.Clone(manifest)
	if a.github && !slices.Contains(names, workbridgev1.GitHubToolName) {
		names = append(names, workbridgev1.GitHubToolName)
	}
	return names
}

// NewLocalAssistantActs wires the relay to the work core client and to the record of finals its turns read. Both are required.
func NewLocalAssistantActs(client AssistantActClient, finals *LocalFinals) (*LocalAssistantActs, error) {
	if client == nil || finals == nil {
		return nil, workleasev1.ErrInvalid
	}
	return &LocalAssistantActs{client: client, finals: finals}, nil
}

// Act relays one call of an attempt and returns the receipt of the core. A call of a tool the manifest does not name is refused before it
// leaves the host. A refusal the core answers is a receipt and records nothing; an applied say or ask records the action key with the
// render digest of the preview the call carried; an applied silent end, reaction or handoff records its action key with the digest of
// its request.
func (a *LocalAssistantActs) Act(ctx context.Context, tools []string, call workconvv1.ActCall) (workconvv1.ActReceipt, error) {
	granted := slices.Contains(tools, call.Tool) || a.github && call.Tool == workbridgev1.GitHubToolName
	if err := call.Validate(); err != nil || !granted {
		return workconvv1.ActReceipt{}, workleasev1.ErrInvalid
	}
	receipt, err := a.client.AssistantAct(ctx, call)
	if err != nil {
		return workconvv1.ActReceipt{}, err
	}
	if !receipt.MatchesCall(call) {
		return workconvv1.ActReceipt{}, workleasev1.ErrInvalid
	}
	if receipt.Outcome != "applied" {
		return receipt, nil
	}
	// The final of the attempt is the action that closed its semantic step in the work core, with the digest the core keeps for it: the
	// message a say or ask made visible, or the request of a silent end, a reaction or a handoff, which make nothing visible (IMPL-083 phase 4).
	var digest string
	switch call.Tool {
	case "say", "ask":
		if call.Preview == nil {
			return receipt, nil
		}
		digest = call.Preview.RenderDigest
	case "silent", "react", "delegate":
		digest = receipt.RequestDigest
	default:
		return receipt, nil
	}
	if err := a.finals.Record(call.ExecutionRequestID, receipt.ActionKey, digest); err != nil {
		return workconvv1.ActReceipt{}, err
	}
	return receipt, nil
}
