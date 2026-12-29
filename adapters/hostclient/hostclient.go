package hostclient

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"sync/atomic"
	"time"

	"go.opentelemetry.io/otel/trace"

	orch "github.com/shanja-glinka/agent-threads/services/main/internal/domain/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/platform/telemetry"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/hostv1"
)

// Transport is the signed machine client; platform/machinehttp.Client
// implements it. A 204 leaves out untouched.
type Transport interface {
	Post(ctx context.Context, path, route string, in, out any) error
}

// Client talks to one Orchestrator for one host. It is safe for concurrent use.
type Client struct {
	http   Transport
	hostID string
	// program reports the update status of the personal program, which every poll carries (IMPL-059 B15c); nil sends none.
	program func() *ports.ProgramStatus
	// turnUnits lists the names of the host's live turn units for a poll that follows an answer with a listEpoch (IMPL-060); nil, or ok
	// false, sends none.
	turnUnits func() (units []string, ok bool)
	// listEpoch is the listEpoch of the latest answer that carried one (IMPL-084 phase 4-O6): the listing of a poll starts after that answer and
	// carries the epoch. Until an answer carries one, a poll sends no listing.
	listEpoch atomic.Pointer[time.Time]
	// generation is the registration generation the host holds now, which every poll carries once it is bound (IMPL-083 phase 5 FIN-ORCH-05);
	// nil, or a generation below one, sends none.
	generation func() int64
}

var _ ports.HostLink = (*Client)(nil)

// New builds the client of hostID.
func New(http Transport, hostID string) *Client { return &Client{http: http, hostID: hostID} }

// WithProgram sets the source of the update status that every poll carries, and returns the client. A client without a
// source polls with an empty body, as before.
func (c *Client) WithProgram(program func() *ports.ProgramStatus) *Client {
	c.program = program
	return c
}

// WithTurnUnits makes every poll that follows an answer with a listEpoch report the turn units of the launcher that are alive (IMPL-060,
// IMPL-084 phase 4-O6).
func (c *Client) WithTurnUnits(units func() (names []string, ok bool)) *Client {
	c.turnUnits = units
	return c
}

// BindGeneration makes every poll carry the registration generation the host holds now, so that the Orchestrator hands a Discussion
// turn and settles attempts only for the process its row of the host names (IMPL-083 phase 5 FIN-ORCH-05). The host worker binds it when it runs
// Discussion turns; a client that is not bound polls with the body it had before. It is called once, before the first poll.
func (c *Client) BindGeneration(current func() int64) {
	c.generation = current
}

// wireProgram converts the update status of the program to its wire form; nil stays nil.
func wireProgram(p *ports.ProgramStatus) *hostv1.ProgramStatus {
	if p == nil {
		return nil
	}
	out := &hostv1.ProgramStatus{State: p.State, Reason: p.Reason, Since: p.Since, Desktop: wireDesktop(p.Desktop)}
	for _, c := range p.CLI {
		out.CLI = append(out.CLI, wire.CLICopyStatus(c))
	}
	if len(p.Providers) > 0 {
		issues := make([]wire.ProviderIssue, 0, len(p.Providers))
		for _, i := range p.Providers {
			issues = append(issues, wire.ProviderIssue(i))
		}
		// A list of plain structs always marshals; a failure would only drop the reasons, never the report.
		if raw, err := json.Marshal(issues); err == nil {
			out.Providers = raw
		}
	}
	if len(p.Logins) > 0 {
		// The provider logins of the program (IMPL-084 D-192). A failure to encode drops the logins alone, never the report.
		if raw, err := json.Marshal(p.Logins); err == nil {
			out.Logins = raw
		}
	}
	return out
}

func translate(err error) error {
	switch wire.CodeOf(err) {
	case wire.CodeStaleFence:
		return errors.Join(orch.ErrStaleFence, err)
	case wire.CodeInvalidState:
		// A host below the version floor is refused with this code and the reason as its message; that is an update to make, not a lost lease.
		if we, ok := errors.AsType[*wire.Error](err); ok && we.Message == orch.ErrHostUpdateRequired.Error() {
			return errors.Join(orch.ErrHostUpdateRequired, err)
		}
		return errors.Join(orch.ErrLeaseLost, err)
	case wire.CodeNotFound:
		return errors.Join(orch.ErrNotFound, err)
	}
	return err
}

// InventoryOf returns the inventory request of hostID for the registration r: the executors, principals and program that the Orchestrator
// records under the generation of r. The legacy registration and the F5 enrolment send the same inventory.
func InventoryOf(hostID string, r ports.HostRegistration) hostv1.RegisterRequest {
	in := hostv1.RegisterRequest{SupportsVariables: r.SupportsVariables, WorkShell: r.WorkShell, Header: wire.V1(), HostID: hostID, Version: r.Version, Generation: r.Generation, Digest: r.Digest, Executors: []hostv1.Executor{}, Principals: []hostv1.Principal{}}
	for _, e := range r.Executors {
		var features []string
		_ = json.Unmarshal(e.Capabilities, &features)
		in.Executors = append(in.Executors, hostv1.Executor{Executor: e.Executor, CLIVersion: e.CLIVersion, BinaryDigest: e.BinaryDigest, Capabilities: features, VerifiedVersion: e.VerifiedVersion})
	}
	for _, p := range r.Principals {
		in.Principals = append(in.Principals, hostv1.Principal{ID: p.ID, Provider: p.Provider, AuthMode: p.AuthMode, CredentialVersion: p.CredentialVersion})
	}
	in.Program = wireProgram(r.Program)
	return in
}

// Register implements [ports.HostLink].
func (c *Client) Register(ctx context.Context, r ports.HostRegistration) (result ports.RegistrationResult, lease, pollTimeout time.Duration, err error) {
	in := InventoryOf(c.hostID, r)
	var out hostv1.RegisterResponse
	if err := c.http.Post(ctx, hostv1.RegisterPath, hostv1.RouteClass, in, &out); err != nil {
		return ports.RegistrationResult{}, 0, 0, translate(err)
	}
	result = ports.RegistrationResult{Generation: out.Generation}
	for _, b := range out.Bindings {
		result.Bindings = append(result.Bindings, ports.BindingResult{ID: b.ID, Status: b.Status, Reason: b.Reason})
	}
	return result, time.Duration(out.LeaseTTLMs) * time.Millisecond, time.Duration(out.PollTimeoutMs) * time.Millisecond, nil
}

// pollBody is the body of every poll, the turn poll and the command poll alike: the wire header and, when the client has a
// source, the update status of the program. The command poll runs while every turn slot is busy, so it keeps the report
// fresh too (IMPL-059 B15d-2).
func (c *Client) pollBody() hostv1.PollRequest {
	in := hostv1.PollRequest{Header: wire.V1()}
	if c.program != nil {
		in.Program = wireProgram(c.program())
	}
	if c.turnUnits != nil {
		// The listing starts after the answer that carried the epoch (IMPL-084 phase 4-O6): a unit missing from it ended after every mark that
		// epoch proves. A poll with no epoch yet sends no listing.
		if epoch := c.listEpoch.Load(); epoch != nil {
			if units, ok := c.turnUnits(); ok {
				if units == nil {
					units = []string{}
				}
				in.TurnUnits = &hostv1.TurnListing{Epoch: *epoch, Live: len(units), Units: units}
			}
		}
	}
	if c.generation != nil {
		in.HostGeneration = max(c.generation(), 0)
	}
	return in
}

// PollCommands implements [ports.HostLink].
func (c *Client) PollCommands(ctx context.Context) ([]ports.HostCommand, error) {
	var out hostv1.CommandsResponse
	if err := c.http.Post(ctx, hostv1.CommandsPollPath(c.hostID), hostv1.RouteClass, c.pollBody(), &out); err != nil {
		return nil, translate(err)
	}
	c.noteEpoch(out.ListEpoch)
	commands := make([]ports.HostCommand, 0, len(out.Commands))
	for _, cmd := range out.Commands {
		commands = append(commands, ports.HostCommand{ID: cmd.ID, RequestedBy: cmd.RequestedBy, HostID: c.hostID, PrincipalID: cmd.PrincipalID, Kind: cmd.Kind, State: cmd.State, Args: cmd.Args, ExpiresAt: cmd.ExpiresAt})
	}
	return commands, nil
}

// UpdateCommand implements [ports.HostLink].
func (c *Client) UpdateCommand(ctx context.Context, id string, u ports.HostCommandUpdate) error {
	in := hostv1.CommandUpdateRequest{Header: wire.V1(), State: u.State, Challenge: u.Challenge, Result: u.Result, Reason: u.Reason}
	return translate(c.http.Post(ctx, hostv1.CommandUpdatePath(id), hostv1.RouteClass, in, &wire.Header{}))
}

// noteEpoch keeps the listEpoch of an answer for the listing of the next poll; an answer without one keeps the last (IMPL-084 phase 4-O6).
func (c *Client) noteEpoch(epoch *time.Time) {
	if epoch != nil && !epoch.IsZero() {
		c.listEpoch.Store(epoch)
	}
}

// Poll implements [ports.HostLink]; ok is false on 204.
func (c *Client) Poll(ctx context.Context) (ports.Envelope, bool, error) {
	var out hostv1.DispatchEnvelope
	if err := c.http.Post(ctx, hostv1.PollPath(c.hostID), hostv1.RouteClass, c.pollBody(), &out); err != nil {
		return ports.Envelope{}, false, translate(err)
	}
	c.noteEpoch(out.ListEpoch)
	if out.AttemptID == "" {
		return ports.Envelope{}, false, nil
	}
	return Envelope(out), true, nil
}

// Envelope converts the wire DispatchEnvelope to the port envelope.
func Envelope(in hostv1.DispatchEnvelope) ports.Envelope {
	env := ports.Envelope{
		Trace:     in.Trace,
		Authority: authorityFromWire(in.Authority), SelectedRoute: routeFromWire(in.SelectedRoute),
		AttemptID: in.AttemptID, JobID: in.JobID, Fence: in.Fence, LeaseTTL: time.Duration(in.LeaseTTLMs) * time.Millisecond,
		PrincipalID: in.PrincipalID, CredentialVersion: in.CredentialVersion, HostGeneration: in.HostGeneration,
		Executor: in.Executor, Model: in.Model, Effort: in.Effort, Mode: in.Mode, Tools: in.Tools,
		SpecDigest: []byte(in.Permit.SpecDigest),
		Payload: ports.Payload{
			SystemPrompt: in.Instructions.SystemPrompt, BehaviorDigest: in.Instructions.BehaviorDigest,
			UserPrompt: in.Input.UserPrompt, OutputSchema: in.Input.OutputSchema, TimeoutMS: in.Limits.TimeoutMs,
			WantResume: in.ContinueRequested, ContextMode: in.ContextMode,
			ContextRevisionID: in.Input.ContextRevisionID, ContextManifestDigest: in.Input.ContextManifestDigest,
			ContextVisibilityEpoch: in.Input.ContextVisibilityEpoch, ContextInputBytes: in.Input.ContextInputBytes,
			ContextTokenEstimate: in.Input.ContextTokenEstimate,
			WorkSkillNames:       slices.Clone(in.WorkSkillNames),
		},
		Permit: ports.Permit{ReservationKey: in.Permit.ReservationKey, AttemptID: in.Permit.AttemptID, SpecDigest: []byte(in.Permit.SpecDigest)},
		Limits: ports.Limits{TimeoutMS: in.Limits.TimeoutMs, MaxOutputBytes: int(in.Limits.MaxOutputBytes), MaxRSSMB: int(in.Limits.MaxRSSMb)},
	}
	env.Payload.NoSessionPersistence = in.NoSessionPersistence
	env.Payload.ObserveOnly = in.ObserveOnly
	env.Payload.AllowWebSearch = in.AllowWebSearch
	if parent := in.LoopParent; parent != nil {
		copied := *parent
		env.Payload.LoopParent = &copied
	}
	if grant := in.PersonalRole; grant != nil {
		copied := *grant
		copied.Tools = slices.Clone(grant.Tools)
		for i := range copied.Tools {
			copied.Tools[i].Arguments = slices.Clone(grant.Tools[i].Arguments)
		}
		env.Payload.PersonalRole = &copied
	}
	if ref := in.WorkTurnRef; ref != nil && ref.Valid() && env.Authority != nil && env.Authority.Origin == orch.OriginCoreWork.Scope() {
		copied := *ref
		env.Payload.WorkTurnRef = &copied
	}
	if ref := in.WorkAttempt; ref != nil {
		// Whole: the marks beside the ids open the skills of the owner and the help of the computer (D-251, D-246).
		copied := *ref
		env.Payload.WorkAttempt = &copied
	}
	if s := in.WorkSession; s != nil && s.Valid() {
		ws := *s
		env.Payload.WorkSession = &ws
	}
	if in.Session.BindingID != "" {
		env.Session = &ports.EnvelopeSession{BindingID: in.Session.BindingID, Generation: in.Session.Generation, NativeHandle: in.Session.NativeHandle}
	}
	if h := in.Discussion; h != nil {
		env.Discussion = &ports.DiscussionHandout{Fence: h.Fence, GrantID: h.Grant.GrantID, ActionKey: h.Grant.ActionKey, ExpiresAt: h.Grant.ExpiresAt, Execution: h.Execution}
	}
	for _, a := range in.Attachments {
		env.Payload.Attachments = append(env.Payload.Attachments, ports.Attachment{
			MediaID: a.MediaID, Status: a.Status, FetchURL: a.FetchURL, FetchToken: a.FetchToken,
			Name: a.Name, MIME: a.MIME, Kind: a.Kind, MessageID: a.MessageID, Reason: a.Reason,
		})
	}
	return env
}

// Heartbeat implements [ports.HostLink]. The body names the traceparent of ctx, as the receipts do: the Orchestrator ignores the
// traceparent header of an attempt route (IMPL-084 phase 4-F20).
func (c *Client) Heartbeat(ctx context.Context, attemptID string, fence int64) (bool, error) {
	var out hostv1.HeartbeatResponse
	in := hostv1.HeartbeatRequest{Header: wire.V1(), Fence: fence, Trace: telemetry.Traceparent(ctx)}
	if err := c.http.Post(ctx, hostv1.HeartbeatPath(attemptID), hostv1.RouteClass, in, &out); err != nil {
		return false, translate(err)
	}
	return out.Cancel, nil
}

// Dispatching implements [ports.HostLink]; its body names the traceparent of ctx, as [Client.Heartbeat] does (IMPL-084 phase 4-F20).
func (c *Client) Dispatching(ctx context.Context, attemptID string, fence int64) error {
	in := hostv1.DispatchingRequest{Header: wire.V1(), Fence: fence, Trace: telemetry.Traceparent(ctx)}
	return translate(c.http.Post(ctx, hostv1.DispatchingPath(attemptID), hostv1.RouteClass, in, &wire.Header{}))
}

// Receipts implements [ports.HostLink]. Every receipt names its trace; when the whole batch has one canonical parent, the request
// carries that parent as its traceparent too, so the Orchestrator sees the receipt's trace in the header (IMPL-083 F20).
func (c *Client) Receipts(ctx context.Context, attemptID string, receipts []orch.Receipt) error {
	in := hostv1.ReceiptsRequest{Header: wire.V1()}
	for _, r := range receipts {
		in.Receipts = append(in.Receipts, hostv1.Receipt{Seq: r.Seq, Kind: string(r.Kind), Fence: r.Fence, Body: r.Body, Trace: canonicalTrace(r.Trace)})
	}
	// The header is the receipts' parent alone: the caller's span is cleared, so a foreign span never becomes the parent of the batch.
	ctx = trace.ContextWithSpanContext(ctx, trace.SpanContext{})
	if parent := commonParent(receipts); parent != "" {
		ctx = telemetry.ContextFromTraceparent(ctx, parent)
	}
	return translate(c.http.Post(ctx, hostv1.ReceiptsPath(attemptID), hostv1.RouteClass, in, &hostv1.ReceiptsResponse{}))
}

// canonicalTrace returns the canonical form of a traceparent, or "" when it is empty or malformed: only a valid parent is sent.
func canonicalTrace(traceparent string) string {
	return telemetry.Traceparent(telemetry.ContextFromTraceparent(context.Background(), traceparent))
}

// commonParent returns the canonical traceparent that every receipt of the batch names, or "" when the receipts name different
// parents, when one names none, or when the batch is empty.
func commonParent(receipts []orch.Receipt) string {
	parent := ""
	for _, r := range receipts {
		canonical := canonicalTrace(r.Trace)
		if canonical == "" || parent != "" && canonical != parent {
			return ""
		}
		parent = canonical
	}
	return parent
}

func authorityFromWire(a *wire.ProviderAuthority) *orch.ProviderAuthority {
	if a == nil {
		return nil
	}
	out := &orch.ProviderAuthority{Origin: a.Origin, ContainerID: a.ContainerID, IntentID: a.IntentID, SubjectID: a.SubjectID, RequesterID: a.RequesterID, BudgetOwnerID: a.BudgetOwnerID, AgentID: a.AgentID, BehaviorVersion: a.BehaviorVersion, FundingPlanID: a.FundingPlanID, FundingEntryID: a.FundingEntryID, FundingEntryDigest: a.FundingEntryDigest, FundingPlanDigest: a.FundingPlanDigest, PersonalHostID: a.PersonalHostID, PersonalWorkerGeneration: a.PersonalWorkerGeneration, FundingRevision: a.FundingRevision, RootOperationID: a.RootOperationID, WorkClass: a.WorkClass, ContextRevisionID: a.ContextRevisionID, ContextManifestDigest: a.ContextManifestDigest, VisibilityEpoch: a.VisibilityEpoch, Bounds: orch.ProviderBounds(a.Bounds)}
	if a.Runtime != nil {
		out.Runtime = &orch.ProviderRuntime{PolicyVersion: a.Runtime.PolicyVersion, Executor: a.Runtime.Executor, Model: a.Runtime.Model, Effort: a.Runtime.Effort, ResolutionReason: a.Runtime.ResolutionReason, PersonalRuntimeAuthorized: a.Runtime.PersonalRuntimeAuthorized}
	}
	for _, r := range a.AllowedRoutes {
		out.AllowedRoutes = append(out.AllowedRoutes, orch.ProviderRoute(r))
	}
	out.WorkspaceMode = a.WorkspaceMode
	out.GrantedCapabilities = slices.Clone(a.GrantedCapabilities)
	return out
}

func routeFromWire(r *wire.ProviderRoute) *orch.ProviderRoute {
	if r == nil {
		return nil
	}
	out := orch.ProviderRoute(*r)
	return &out
}
