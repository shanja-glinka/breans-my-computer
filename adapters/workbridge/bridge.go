// Package workbridge carries the local Work runtime to Core over the Orchestrator host routes (IMPL-067 B3).
// It implements workstate.Executor and workstate.Registrar: the owner's work core sends register, submit,
// status and cancel as its own host, and the Orchestrator adds the authority of that host before it
// forwards the request. A request body never carries an owner, a host, a payer, a permit or a route.
//
// Each call returns one of two outcomes. A report is an answer of Core, and the runtime records it. A final
// refusal of the Orchestrator on a submit is returned as a failed report with its code, so the runtime records
// it once. Any other failure, including a transport failure, a server error, a timeout, or a submit that Core
// has not accepted yet (pending, waiting-computer or waiting-capability), is returned as an error, and the runtime retries the same
// execution request id. A status or cancel answer that is not accepted yet is a pending report, not an error.
package workbridge

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/platform/machinehttp"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/hostv1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workleasev1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// StateLoader returns the stored state of a work. The submit needs the goal of its item and the configuration
// revision of its work, which the outbox request does not carry; workstate.Store satisfies it.
type StateLoader interface {
	// Load returns the current state of the work, or an error when the work is not registered.
	Load(ctx context.Context, workID string) (work.State, error)
}

// Bridge sends the requests of one owner's work core to the Orchestrator host routes of one host. It is
// safe for concurrent use, because its client is.
type Bridge struct {
	client    *machinehttp.Client
	host      string
	states    StateLoader
	workspace string
	container ContainerSink
	coreCaps  CoreCapabilitiesSink
	limits    ServiceLimitsSink
	attempts  CreationAttempts
	holdLimit time.Duration
	// commandWaitOff and runsWaitOff latch the held waits off once Core refused them (IMPL-083 phase 2, design D4): the poll and the
	// wait go on without holding until the process restarts.
	commandWaitOff atomic.Bool
	runsWaitOff    atomic.Bool
	// stalls are the works whose events Core does not accept, which the command poll reports (IMPL-119, stall.go); stallReportOff
	// latches the report off once a Core that does not know it refused a poll carrying it.
	stallMu        sync.Mutex
	stalls         map[string]workstate.PushStall
	stallReportOff atomic.Bool
	stallLast      string // the last work reported while more are stalled than one poll carries
	// typedWork asks the command poll for typed Work deliveries and checks each answer; WithTypedWork sets it when the local
	// assistant lane takes typed commands, and only at construction (IMPL-083 phase 4).
	typedWork bool
}

var (
	_ workstate.Executor  = (*Bridge)(nil)
	_ workstate.Registrar = (*Bridge)(nil)
)

// Option configures a [Bridge].
type Option func(*Bridge)

// WithWorkspaceMode sets the work folder mode (none, read or write, D-113) that this computer registers its works
// with. Only the mode is sent; the folder path never leaves the computer. Without it a registration names no mode.
func WithWorkspaceMode(mode string) Option {
	return func(b *Bridge) { b.workspace = mode }
}

// ContainerSink receives the container id Core gave a work, from the answer of a registration (IMPL-067 B4 N6). An
// error leaves the registration unconfirmed, so the next pass registers again and calls the sink again; a repeated call
// with the same id must change nothing.
type ContainerSink func(ctx context.Context, workID, containerID string) error

// WithContainerSink makes the bridge hand the container id of each confirmed registration to sink. An answer of a Core
// that predates the container id carries none, and the sink is not called for it.
func WithContainerSink(sink ContainerSink) Option {
	return func(b *Bridge) { b.container = sink }
}

// CoreCapabilitiesSink receives the protocol capabilities Core named in the answer to the registration of a work
// (RegisterResponse.CoreCapabilities, IMPL-067 10B, K106). It is called for every confirmed registration, also with
// none, and an error leaves the registration unconfirmed like a failed container sink; a repeated call with the same
// capabilities must change nothing.
type CoreCapabilitiesSink func(ctx context.Context, workID string, capabilities []string) error

// WithCoreCapabilitiesSink makes the bridge hand the capabilities of Core for each confirmed registration to sink.
func WithCoreCapabilitiesSink(sink CoreCapabilitiesSink) Option {
	return func(b *Bridge) { b.coreCaps = sink }
}

// ServiceLimitsSink receives the limits of the policy Core froze for a work, named in the answer to its registration
// (RegisterResponse.ServiceLimits, IMPL-067 10E-0, K120). It is called for a confirmed registration whose answer carries
// them, before the capabilities sink, and an error leaves the registration unconfirmed. Core sends the same values with
// every registration of the work, so the sink records them once and a repeated call must change nothing.
type ServiceLimitsSink func(ctx context.Context, workID string, limits workbridgev1.ServiceLimits) error

// WithServiceLimitsSink makes the bridge hand the frozen limits of each confirmed registration to sink.
func WithServiceLimitsSink(sink ServiceLimitsSink) Option {
	return func(b *Bridge) { b.limits = sink }
}

// CreationAttempts names the creation attempt (IMPL-067 B5) a registration of a work carries: the host built the work
// for the attempt and registers it as the success of the attempt. A work with no open attempt has none.
type CreationAttempts interface {
	// CreationAttempt returns the open attempt of the work and whether there is one.
	CreationAttempt(ctx context.Context, workID string) (int64, bool, error)
}

// WithCreationAttempts makes a registration (not a rebind) carry the open creation attempt of its work. Without it
// no registration names an attempt.
func WithCreationAttempts(attempts CreationAttempts) Option {
	return func(b *Bridge) { b.attempts = attempts }
}

// New builds a bridge that signs its calls through client as hostID, and reads the work states from states.
// The client must sign with the personal machine key of that host.
func New(client *machinehttp.Client, hostID string, states StateLoader, opts ...Option) (*Bridge, error) {
	if client == nil || states == nil {
		return nil, errors.New("work bridge needs a client and a state loader")
	}
	if hostID == "" {
		return nil, errors.New("work bridge needs the host id it signs as")
	}
	b := &Bridge{client: client, host: hostID, states: states}
	for _, opt := range opts {
		opt(b)
	}
	if err := checkWorkspaceMode(b.workspace); err != nil {
		return nil, err
	}
	return b, nil
}

// Register confirms the registration of w with the Orchestrator for this host: its id, its configuration
// revision and its participants with their agents. The representative is the owner and is not sent. A
// call that fails for any reason returns an error, so the registration stays in the outbox and holds the
// attempts of the work until a later pass confirms it.
func (b *Bridge) Register(ctx context.Context, w work.Work) error {
	_, err := b.register(ctx, w, false, 0)
	return err
}

// BridgeGrant registers w again negotiating route grants and returns the Bridge grant Core answered for the Work's current route
// (IMPL-083 phase 4 L1). found is false when Core holds no route of the Work and declined the grant; the registration itself stands as a
// plain one. The grant is checked for its shape and Work here; Core checks its signature and route when a run presents it.
func (b *Bridge) BridgeGrant(ctx context.Context, w work.Work) (workleasev1.RouteGrant, bool, error) {
	resp, err := b.register(ctx, w, false, workleasev1.RouteGrantVersion)
	if err != nil {
		return workleasev1.RouteGrant{}, false, err
	}
	if resp.RouteVersion == 0 && resp.RouteGrant == nil {
		return workleasev1.RouteGrant{}, false, nil
	}
	g := resp.RouteGrant
	if resp.RouteVersion != workleasev1.RouteGrantVersion || g == nil || !g.Valid() || g.Route != workleasev1.RouteBridge || g.Scope.WorkID != w.ID {
		return workleasev1.RouteGrant{}, false, fmt.Errorf("register work %q: invalid bridge grant", w.ID)
	}
	return *g, true, nil
}

// Rebind registers w for this host as the owner's explicit move of the work (IMPL-067 B3b R3). It answers like
// Register, and a work bound to another host is moved here only by this call.
func (b *Bridge) Rebind(ctx context.Context, w work.Work) error {
	_, err := b.register(ctx, w, true, 0)
	return err
}

// register sends the registration of w and returns Core's answer; rebind sets the explicit move of the work to this host, and a
// routeVersion other than 0 negotiates route grants.
func (b *Bridge) register(ctx context.Context, w work.Work, rebind bool, routeVersion int) (resp workbridgev1.RegisterResponse, err error) {
	if err := checkRevision(w.ConfigRevision); err != nil {
		return resp, err
	}
	participants := make([]workbridgev1.Participant, 0, len(w.Participants))
	for _, p := range w.Participants {
		participants = append(participants, workbridgev1.Participant{ParticipantID: p.ID, AgentID: p.AgentID})
	}
	body := workbridgev1.RegisterBody{
		WorkID: w.ID, ConfigRevision: w.ConfigRevision, Composition: workbridgev1.Composition{Participants: participants},
		Rebind: rebind, WorkspaceMode: b.workspace, RouteVersion: routeVersion,
	}
	if registrations, ok := b.states.(interface {
		PolicyRegistration(context.Context, string, string) (workstate.ServicePolicyRegistration, bool, error)
	}); ok {
		registration, found, err := registrations.PolicyRegistration(ctx, w.ID, w.ConfigRevision)
		if err != nil {
			return resp, fmt.Errorf("register work %q: load policy revision: %w", w.ID, err)
		}
		if found && registration.RefusalCode != "" {
			return resp, &workstate.PolicyRegistrationRefusedError{Reason: registration.RefusalCode}
		}
		if found && registration.Digest == "" {
			if rebind {
				return resp, fmt.Errorf("register work %q: policy revision %q is unresolved; confirm or recover it before rebinding", w.ID, w.ConfigRevision)
			}
			change := registration.Change
			wireChange := workbridgev1.ServicePolicyChange(change)
			body.PolicyChange = &wireChange
		}
	}
	if b.attempts != nil && !rebind && body.PolicyChange == nil {
		attempt, open, err := b.attempts.CreationAttempt(ctx, w.ID)
		if err != nil {
			return resp, fmt.Errorf("register work %q: read its creation attempt: %w", w.ID, err)
		}
		if open {
			body.CreationAttempt = attempt
		}
	}
	req := workbridgev1.HostRegisterRequest{Header: wire.V1(), RegisterBody: body}
	if err := b.post(ctx, workbridgev1.HostRegisterPathFormat, req, &resp); err != nil {
		if code, final := finalRefusal(err); final {
			if body.PolicyChange != nil {
				return resp, &workstate.PolicyRegistrationRefusedError{Reason: string(code)}
			}
			return resp, &workstate.RefusedError{Reason: string(code)}
		}
		if isCode(err, workbridgev1.CodeBoundElsewhere) {
			return resp, fmt.Errorf("register work %q: %w", w.ID, workstate.ErrBoundElsewhere)
		}
		return resp, fmt.Errorf("register work %q: %w", w.ID, err)
	}
	if resp.WorkID != w.ID || resp.ConfigRevision != w.ConfigRevision {
		return resp, fmt.Errorf("register work %q: answered for work %q revision %q", w.ID, resp.WorkID, resp.ConfigRevision)
	}
	if body.PolicyChange != nil {
		if resp.PolicyAck == nil || !resp.PolicyAck.Equal(*body.PolicyChange) || !limitsMatch(resp.ServiceLimits, *body.PolicyChange) {
			return resp, fmt.Errorf("register work %q: missing or conflicting policy acknowledgement", w.ID)
		}
		recorder, ok := b.states.(interface {
			ConfirmPolicyRegistration(context.Context, string, string, workstate.ServicePolicyAck) error
		})
		if !ok {
			return resp, fmt.Errorf("register work %q: no durable policy acknowledgement receiver", w.ID)
		}
		c := resp.PolicyAck
		ack := workstate.ServicePolicyAck{ServicePolicyChange: workstate.ServicePolicyChange(c.ServicePolicyChange), PolicyDigest: c.PolicyDigest}
		if err := recorder.ConfirmPolicyRegistration(ctx, w.ID, w.ConfigRevision, ack); err != nil {
			return resp, fmt.Errorf("register work %q: confirm policy revision: %w", w.ID, err)
		}
	} else if resp.PolicyAck != nil {
		return resp, fmt.Errorf("register work %q: unexpected policy acknowledgement", w.ID)
	}
	if b.container != nil && resp.ContainerID != "" {
		if err := b.container(ctx, w.ID, resp.ContainerID); err != nil {
			return resp, fmt.Errorf("register work %q: store its container: %w", w.ID, err)
		}
	}
	if b.limits != nil && resp.ServiceLimits != nil {
		if err := b.limits(ctx, w.ID, *resp.ServiceLimits); err != nil {
			return resp, fmt.Errorf("register work %q: store the limits of core: %w", w.ID, err)
		}
	}
	if b.coreCaps != nil {
		if err := b.coreCaps(ctx, w.ID, resp.CoreCapabilities); err != nil {
			return resp, fmt.Errorf("register work %q: store the capabilities of core: %w", w.ID, err)
		}
	}
	return resp, nil
}

// Start submits the attempt that req describes. The body takes the item goal as its instruction and the
// attempt number, which is the failed attempts of the item plus one, from the stored state. The role, the data
// layer, the action schema flag and the configuration revision come from the snapshot frozen with the attempt, so
// a resend never changes the body (B4 N3). A pending, waiting-computer or waiting-capability answer is an error, so
// the request stays in the outbox and is submitted again with the same execution request id. Every other answer is a report, and a running answer is accepted. A final refusal of
// the Orchestrator comes back as a failed report with its code.
func (b *Bridge) Start(ctx context.Context, req work.Outgoing) (workstate.ExecutionReport, error) {
	st, err := b.states.Load(ctx, req.WorkID)
	if err != nil {
		return workstate.ExecutionReport{}, fmt.Errorf("load work %q: %w", req.WorkID, err)
	}
	it, ok := st.Item(req.ItemID)
	if !ok {
		return workstate.ExecutionReport{}, fmt.Errorf("item %q is not in work %q", req.ItemID, req.WorkID)
	}
	revision := st.Work.ConfigRevision
	snap, framed := st.AttemptSnapshot(req.ExecutionRequestID)
	if framed && snap.ConfigRevision != "" {
		revision = snap.ConfigRevision
	}
	if err := checkRevision(revision); err != nil {
		return workstate.ExecutionReport{}, err
	}
	body := workbridgev1.SubmitBody{
		ExecutionRequestID: req.ExecutionRequestID,
		WorkID:             req.WorkID,
		ConfigRevision:     revision,
		ItemID:             req.ItemID,
		Attempt:            int64(it.Attempts) + 1,
		Generation:         req.Generation,
		ParticipantID:      req.ParticipantID,
		Instruction:        it.DispatchInstruction(),
	}
	if framed {
		body.Development = snap.Development
		body.ProjectRead = snap.ProjectRead
		body.Role, body.Context, body.Schema, body.SchemaKind = snap.Role, snap.Context, snap.Schema, snap.SchemaKind
		if snap.SessionKey != "" {
			// The session of the task (IMPL-072 A1): only a work whose Core announced it has a key, so an older Core never reads one.
			body.Session = &workbridgev1.TaskSession{Key: snap.SessionKey, ResumeAfter: snap.ResumeAfter, Delta: snap.SessionDelta}
		}
	}
	if workleasev1.RoutedExecutionID(req.ExecutionRequestID) {
		// A run key of a routed Work presents the Bridge grant that holds it (IMPL-083 phase 4 L1); without one the run waits, it is never
		// sent as an unrouted run.
		routes, ok := b.states.(workstate.BridgeRoutes)
		if !ok {
			return workstate.ExecutionReport{}, fmt.Errorf("submit execution request %q: no bridge grants", req.ExecutionRequestID)
		}
		grant, found, err := routes.BridgeGrantOf(ctx, req.WorkID, req.ExecutionRequestID)
		if err != nil {
			return workstate.ExecutionReport{}, fmt.Errorf("submit execution request %q: read its bridge grant: %w", req.ExecutionRequestID, err)
		}
		if !found {
			return workstate.ExecutionReport{}, fmt.Errorf("submit execution request %q: %w (no bridge grant holds its key)", req.ExecutionRequestID, workstate.ErrNotAccepted)
		}
		body.RouteVersion, body.RouteGrant = workleasev1.RouteGrantVersion, &grant
	}
	var rep workbridgev1.Report
	if err := b.post(ctx, workbridgev1.HostSubmitPathFormat, workbridgev1.HostSubmitRequest{Header: wire.V1(), SubmitBody: body}, &rep); err != nil {
		if code, final := finalRefusal(err); final {
			return workstate.ExecutionReport{ExecutionRequestID: req.ExecutionRequestID, Status: workstate.ExecutionFailed, Reason: string(code)}, nil
		}
		return workstate.ExecutionReport{}, fmt.Errorf("submit execution request %q: %w", req.ExecutionRequestID, err)
	}
	out, err := reportOf(req.ExecutionRequestID, rep)
	if err != nil {
		return workstate.ExecutionReport{}, err
	}
	if isWaiting(rep.Status) {
		return workstate.ExecutionReport{}, fmt.Errorf("submit execution request %q: %w (%s %s)", req.ExecutionRequestID, workstate.ErrNotAccepted, rep.Status, rep.Reason)
	}
	return out, nil
}

// Status asks Core for what it knows about one execution request. Every failure is an error, not a report:
// a refusal here must not end a run that Core may still be running, so the runtime asks again.
func (b *Bridge) Status(ctx context.Context, executionRequestID string) (workstate.ExecutionReport, error) {
	return b.query(ctx, workbridgev1.HostStatusPathFormat, executionRequestID)
}

// Cancel asks Core to stop one execution request and returns Core's current view of it. Every failure is an
// error, not a report, for the same reason as Status: a refused cancel must stay in the outbox until Core
// answers it. The answer may still be running; only a terminal report confirms the stop, and the runtime decides.
func (b *Bridge) Cancel(ctx context.Context, executionRequestID string) (workstate.ExecutionReport, error) {
	return b.query(ctx, workbridgev1.HostCancelPathFormat, executionRequestID)
}

// query sends a status or cancel request for one execution request and maps the report.
func (b *Bridge) query(ctx context.Context, format, executionRequestID string) (workstate.ExecutionReport, error) {
	body := workbridgev1.RequestBody{ExecutionRequestID: executionRequestID}
	req := workbridgev1.HostRequest{Header: wire.V1(), RequestBody: body}
	var rep workbridgev1.Report
	if err := b.post(ctx, format, req, &rep); err != nil {
		return workstate.ExecutionReport{}, fmt.Errorf("execution request %q: %w", executionRequestID, err)
	}
	return reportOf(executionRequestID, rep)
}

// post sends in to the host route of format for this bridge's host, under the host route class that the
// host worker signs with.
func (b *Bridge) post(ctx context.Context, format string, in, out any) error {
	path := fmt.Sprintf(format, url.PathEscape(b.host))
	return b.client.Post(ctx, path, hostv1.RouteClass, in, out)
}

// limitsMatch reports whether the limits Core answered hold every limit the policy change named (IMPL-069).
func limitsMatch(l *workbridgev1.ServiceLimits, c workbridgev1.ServicePolicyChange) bool {
	if l == nil || l.CooperatorTurnsPerHour != c.CooperatorTurnsPerHour {
		return false
	}
	ints := [][2]int{{c.AmbientTurnsPerHour, l.AmbientTurnsPerHour}, {c.InboxTurnsPerHour, l.InboxTurnsPerHour}, {c.NoProgressTurns, l.NoProgressTurns}, {c.ContinuesPerItem, l.ContinuesPerItem}, {c.SessionPressurePercent, l.SessionPressurePercent}}
	for _, p := range ints {
		if p[0] > 0 && p[0] != p[1] {
			return false
		}
	}
	ms := [][2]int64{{c.AnswerWindowMs, l.AnswerWindowMs}, {c.ProviderDeferralMs, l.ProviderDeferralMs}, {c.ReconsiderMinMs, l.ReconsiderMinMs}, {c.ReconsiderMaxMs, l.ReconsiderMaxMs}, {c.TurnTimeoutMs, l.TurnTimeoutMs}, {c.SessionBudgetTokens, l.SessionBudgetTokens}}
	for _, p := range ms {
		if p[0] > 0 && p[0] != p[1] {
			return false
		}
	}
	// Named settings of participants are the ones Core answered, and a reset leaves none (IMPL-072, D-148).
	if (len(c.SessionParticipants) > 0 && !slices.Equal(c.SessionParticipants, l.SessionParticipants)) || (c.ResetSessionParticipants && len(l.SessionParticipants) > 0) {
		return false
	}
	// A reset turn timeout shows as none in the limits Core answered.
	return !c.ResetTurnTimeout || l.TurnTimeoutMs == 0
}
