package hostworker

import (
	"context"
	"errors"
	"slices"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workleasev1"
)

// BeginCancel commits the attempt tombstone ahead of an actual writer close.
// It can return a final no-send only before a write intent exists.
func (b *LocalWorkLedger) BeginCancel(ctx context.Context, req workleasev1.CancelRequest) (workleasev1.CancelResponse, error) {
	if wire.CheckVersion(req.V) != nil || req.Validate() != nil {
		return workleasev1.CancelResponse{}, workleasev1.ErrInvalid
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	record, err := b.exactRecord(req.StatusRequest)
	switch {
	case errors.Is(err, errLocalNotFound):
		record = localWorkRecord{
			Host: b.host, State: workleasev1.LocalState{Header: wire.V1(), Attempt: req.Attempt, Version: 1},
		}
	case err != nil:
		return workleasev1.CancelResponse{}, err
	case record.Cancel != nil:
		if req != *record.Cancel {
			return workleasev1.CancelResponse{}, errLocalConflict
		}
		return localCancelResponse(record.State, req)
	default:
		record.State.Version++
	}
	record.Cancel = &req
	if record.State.Intent == nil && record.State.Terminal == nil {
		record.State.Stage = workleasev1.StoppedBeforeStart
		record.State.Terminal = localNoSend(record, req.OperationID, record.State.Version)
	}
	if err := b.saveLocalRecord(ctx, record); err != nil {
		return workleasev1.CancelResponse{}, err
	}
	return localCancelResponse(record.State, req)
}

func localCancelResponse(state workleasev1.LocalState, req workleasev1.CancelRequest) (workleasev1.CancelResponse, error) {
	digest, err := workleasev1.DigestOf(req)
	return workleasev1.CancelResponse{
		LocalState: state, OperationID: req.OperationID, CancelEpoch: req.CancelEpoch, CancelDigest: digest,
	}, err
}

func localNoSend(record localWorkRecord, operation string, revision int64) *workleasev1.LocalTerminalV1 {
	evidence := struct {
		Attempt     workleasev1.Attempt
		OperationID string
		Broker      string
	}{record.State.Attempt, operation, record.Host.BrokerInstance}
	// The receipt binds the tombstone that previously proved absence of any
	// writer intent under the same journal lock.
	digest, _ := workleasev1.DigestOf(evidence)
	return &workleasev1.LocalTerminalV1{
		Header: wire.V1(), ExecutionRequestID: record.State.ExecutionRequestID, ReportRevision: revision,
		EndState: workleasev1.NotStarted, ObservedUsage: &workleasev1.Usage{},
		NoSendProof: &workleasev1.NoSendProof{
			Kind: "no_send", BrokerInstance: record.Host.BrokerInstance,
			WriterGeneration: record.Host.WorkerGeneration, Digest: digest,
		},
	}
}

// LocalWriterClosure closes actual writer handles for the supplied durable
// attempts. It must join in-flight spawn and enforce the requested barrier;
// an unobserved, timed-out or foreign writer is an error.
type LocalWriterClosure func(context.Context, workleasev1.Close, []workleasev1.LocalState) ([]string, error)

// CloseWriter commits the revoke before contacting a protected writer. It
// persists an exact ACK only after the writer reports the requested barrier.
func (b *LocalWorkLedger) CloseWriter(ctx context.Context, request workleasev1.Close, closeActual LocalWriterClosure) (workleasev1.ClosedAck, error) {
	if wire.CheckVersion(request.V) != nil || request.Validate() != nil || request.Host.HostID != b.host.HostID {
		return workleasev1.ClosedAck{}, workleasev1.ErrInvalid
	}
	pending, attempts, priorAck, err := b.fenceLocalWriter(ctx, request)
	if err != nil {
		return workleasev1.ClosedAck{}, err
	}
	if priorAck != nil {
		return *priorAck, nil
	}
	writers := []string{}
	if len(pending) > 0 {
		if closeActual == nil {
			return workleasev1.ClosedAck{}, errLocalUncertain
		}
		writers, err = closeActual(ctx, request, pending)
		if err != nil {
			return workleasev1.ClosedAck{}, err
		}
		if len(writers) == 0 {
			return workleasev1.ClosedAck{}, errLocalUncertain
		}
	}
	digest, err := workleasev1.DigestOf(request)
	if err != nil {
		return workleasev1.ClosedAck{}, err
	}
	ack := workleasev1.ClosedAck{Close: request, Digest: digest, ClosedWriters: writers, Attempts: attempts}
	if !ack.Matches(request) {
		return workleasev1.ClosedAck{}, workleasev1.ErrInvalid
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if committed := b.state.Fences[request.OperationID].Ack; committed != nil {
		return *committed, nil
	}
	next := b.copyLocalState()
	next.Fences[request.OperationID] = localWorkClosure{Request: request, Ack: &ack}
	if request.CloseMode == workleasev1.ProcessClosed {
		for _, state := range pending {
			r := next.Records[state.ExecutionRequestID]
			r.WriterClosed = true
			next.Records[state.ExecutionRequestID] = r
		}
	}
	if err := b.commitLocalState(ctx, next); err != nil {
		return workleasev1.ClosedAck{}, err
	}
	return ack, nil
}

func (b *LocalWorkLedger) fenceLocalWriter(ctx context.Context, request workleasev1.Close) ([]workleasev1.LocalState, []string, *workleasev1.ClosedAck, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	prior, ok := b.state.Fences[request.OperationID]
	if ok && prior.Request != request {
		return nil, nil, nil, errLocalConflict
	}
	if prior.Ack != nil {
		return nil, nil, prior.Ack, nil
	}
	next := b.copyLocalState()
	next.Fences[request.OperationID] = localWorkClosure{Request: request}
	pending := []workleasev1.LocalState{}
	attempts := []string{}
	for id, record := range next.Records {
		if record.Offer == nil || !localFenceAffects(request, *record.Offer, record.Host) {
			continue
		}
		if record.State.Intent != nil && !record.WriterClosed &&
			(record.State.Terminal == nil || record.State.Terminal.EndState == workleasev1.OutcomeUnknown ||
				request.CloseMode == workleasev1.ProcessClosed && record.State.Terminal.EndState != workleasev1.NotStarted) {
			pending = append(pending, record.State)
			attempts = append(attempts, id)
		}
		if record.State.Intent == nil && record.State.Terminal == nil {
			attempts = append(attempts, id)
			record.State.Stage, record.State.Version = workleasev1.StoppedBeforeStart, record.State.Version+1
			record.State.Terminal = localNoSend(record, request.OperationID, record.State.Version)
			next.Records[id] = record
		}
	}
	slices.Sort(attempts)
	if err := b.commitLocalState(ctx, next); err != nil {
		return nil, nil, nil, err
	}
	if len(attempts) > workleasev1.MaxBatch {
		return nil, nil, nil, errLocalUncertain
	}
	return pending, attempts, nil, nil
}

func (b *LocalWorkLedger) blockedLocalInput(request workleasev1.StartRequest, host workleasev1.HostScope) (workleasev1.Close, bool) {
	var matched workleasev1.Close
	for _, entry := range b.state.Fences {
		f := entry.Request
		if localFenceAffects(f, request, host) &&
			(matched.OperationID == "" || f.Policy == workleasev1.StopPolicy && matched.Policy != workleasev1.StopPolicy ||
				f.Policy == matched.Policy && f.NewGeneration > matched.NewGeneration) {
			matched = f
		}
	}
	return matched, matched.OperationID != ""
}

func localFenceAffects(f workleasev1.Close, r workleasev1.StartRequest, host workleasev1.HostScope) bool {
	if host.HostID != f.Host.HostID || r.Scope.OwnerID != f.Scope.OwnerID || r.Scope.WorkID != f.Scope.WorkID {
		return false
	}
	switch f.Policy {
	case workleasev1.StopPolicy:
		return r.StopEpoch < f.NewGeneration || r.Scope.RouteEpoch <= f.Scope.RouteEpoch
	case workleasev1.CancelPolicy:
		return r.ExecutionRequestID == f.ExecutionRequestID
	case workleasev1.HostPolicy:
		return host.HostPolicyGeneration < f.NewGeneration
	case workleasev1.ProviderScopePolicy:
		return host.ProviderScopeGeneration < f.NewGeneration
	case workleasev1.CredentialPolicy:
		return host.PrincipalID == f.Host.PrincipalID && host.CredentialVersion < f.NewGeneration
	case workleasev1.BindingPolicy:
		return r.Scope.BindingEpoch < f.NewGeneration
	case workleasev1.RoutePolicy:
		return r.Scope.RouteEpoch < f.NewGeneration
	case workleasev1.AgentPolicy:
		return r.Participant.AgentID == f.PolicySubjectID && r.Participant.AgentPolicyGeneration < f.NewGeneration
	case workleasev1.PausePolicy:
		return r.ItemID == f.PolicySubjectID && r.PauseEpoch < f.NewGeneration
	case workleasev1.MoodPolicy:
		return r.Scope.ConversationID == f.PolicySubjectID && r.Context.MoodEpoch < f.NewGeneration
	}
	return false
}
