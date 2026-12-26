package workruntime

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/ports"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workleasev1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// ScheduleRequest asks for attempts of the ready items of a work. An empty ParticipantID
// schedules every participant in the order of the work.
type ScheduleRequest struct {
	WorkID        string
	Origin        threadcore.Origin
	ParticipantID string
}

// Schedule starts attempts for ready items. Before the transaction it reserves one attempt
// slot and one execution request id for every attempt the work can run at once, so the
// store writes the attempt, the new state and the execute request in one Apply. The
// transition calls no executor; Deliver hands the execute request over after the commit.
type Schedule struct {
	audience       ExchangeAudience
	store          workstate.Store
	ids            ports.IDGenerator
	clock          ports.Clock
	journal        journalReader
	docs           repoDocReader
	stack          StackReader
	tools          roleToolReader
	team           TeamStore
	runs           ProjectRuns
	stage          func(context.Context, TurnStage)
	grants         BridgeGrants
	log            *slog.Logger
	first          firstRoutes
	deliveryChecks *ResultChecks
	interrupted    *Interrupted
}

// BridgeGrants asks Core for the Bridge grant of a Work (IMPL-083 phase 4 L1): a registration that negotiates route grants. It is the same
// call for the next grant of a routed Work and for the first grant of a Work Workcore holds no route of yet (IMPL-084 phase 2-2g-c).
// found is false when Core holds no route of the Work.
type BridgeGrants interface {
	BridgeGrant(ctx context.Context, w work.Work) (grant workleasev1.RouteGrant, found bool, err error)
}

// WithBridgeGrants gives the schedule the source of Bridge grants. A routed Work takes its next keys from it, and a Work Workcore holds no
// route of asks it for the first grant, which becomes the route of the Work (IMPL-084 phase 2-2g-c). Without it a routed Work schedules only
// on the keys of the grants it already holds, and a Work with no route gets no slot. It returns uc.
func (uc *Schedule) WithBridgeGrants(g BridgeGrants) *Schedule {
	uc.grants = g
	return uc
}

// WithLogger sets the log of the schedule, where a work that holds no route is named with the reason it gets no run slot. A nil
// log is a discard logger, so nothing is logged. It returns uc.
func (uc *Schedule) WithLogger(log *slog.Logger) *Schedule {
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	uc.log = log
	return uc
}

// WithFirstGrantBackoff sets the first time between two asks of Core for the first Bridge grant of the same Work: a Work whose conversation
// is not linked yet has no route in Core, and the schedule asks again no sooner than d, then twice as late after each unanswered ask, up to one
// minute (or d when d is longer). A route of the Work starts the backoff again. The interval of the scheduler in the host is d; zero asks on
// every schedule. It returns uc.
func (uc *Schedule) WithFirstGrantBackoff(d time.Duration) *Schedule {
	uc.first.every = max(d, 0)
	return uc
}

// heldApplier is a store that tells a schedule, in its transaction, which ready items the local assistant lane claimed
// (IMPL-083 phase 4 L4W); *worksqlite.Store is one.
type heldApplier interface {
	ApplyHeld(ctx context.Context, workID, commandID, fingerprint string, held func(items, projectPeerPaths []string), fn workstate.Transition) (workstate.Receipt, work.State, error)
}

// repoDocReader reads the instruction files of the repository in the work folder of a work.
type repoDocReader interface {
	// RepoDocs returns the instruction files of the work folder of the work; none when it has no folder.
	RepoDocs(ctx context.Context, workID string) []work.RepoDoc
}

// journalReader reads the stored events of a work: the one method of workstate.Journal the observations of the ambient need.
type journalReader interface {
	// JournalEvents returns up to limit stored events of the work with seq at least from, in order.
	JournalEvents(ctx context.Context, workID string, from int64, limit int) ([]workstate.JournalEvent, error)
}

// WithInterrupted makes the schedule tell an attempt what the one before it left when it was cut off (D-245). It returns uc.
func (uc *Schedule) WithInterrupted(i *Interrupted) *Schedule {
	uc.interrupted = i
	return uc
}

// NewSchedule wires the scenario to the store of the works and to the identifier generator.
func NewSchedule(store workstate.Store, ids ports.IDGenerator) *Schedule {
	return &Schedule{store: store, ids: ids, log: slog.New(slog.DiscardHandler)}
}

// WithClock gives the schedule the clock of the host: each command then carries its time, which stamps the attempts it
// starts and drives the hourly limit of inbox turns. Without a clock the command carries no time and that limit is not
// checked, and neither is it for a work without cooperation, whose attempts keep the encoding they had. It returns uc.
func (uc *Schedule) WithClock(c ports.Clock) *Schedule {
	uc.clock = c
	return uc
}

// WithProjectDeliveryChecks uses the pinned local monitor to confirm a queued lead review before starting a turn.
func (uc *Schedule) WithProjectDeliveryChecks(checks *ResultChecks) *Schedule {
	uc.deliveryChecks = checks
	return uc
}

// WithJournal gives the schedule the journal of the works: before a schedule it reads, for every observation of the changes in
// a range that may start, a page of the events of that range (work.State.ObservationReads), and the ambient is shown them
// (IMPL-067 F-024). Without it the ambient is told that the events were not received, and nothing of the range counts as
// studied. It returns uc.
func (uc *Schedule) WithJournal(j journalReader) *Schedule {
	uc.journal = j
	return uc
}

// WithRepoDocs gives the schedule the reader of the instruction files of the repository in the work folder (IMPL-070,
// D-127): the attempts a schedule starts are shown them in their data layer. Without it no attempt is shown any. It
// returns uc.
func (uc *Schedule) WithRepoDocs(r repoDocReader) *Schedule {
	uc.docs = r
	return uc
}

// WithRoleTools gives the schedule the reader of the tools written for the roles (IMPL-070, D-129): an attempt a schedule
// starts is shown the tools of its role and the state of the owner's allowance. Without it no attempt is shown any. It
// returns uc.
func (uc *Schedule) WithRoleTools(r roleToolReader) *Schedule {
	uc.tools = r
	return uc
}

// WithStage makes the schedule report the queued stage of the execute requests it posts to f: once for each request, when the
// command that posts it is applied. A replayed command, or a later schedule that posts nothing, reports nothing. It returns uc.
func (uc *Schedule) WithStage(f func(context.Context, TurnStage)) *Schedule {
	uc.stage = f
	return uc
}

// Execute schedules req and returns the result of the command. A work with no ready item
// returns a receipt of a command that changed nothing.
func (uc *Schedule) Execute(ctx context.Context, req ScheduleRequest) (CommandResult, error) {
	if req.WorkID == "" {
		return CommandResult{}, fmt.Errorf("%w: a schedule needs a work id", work.ErrInvalid)
	}
	st, err := uc.store.Load(ctx, req.WorkID)
	if err != nil {
		return CommandResult{}, fmt.Errorf("load work %q: %w", req.WorkID, err)
	}
	if st.Work.LocalOnly {
		return CommandResult{State: st}, nil
	}
	if registrations, ok := uc.store.(workstate.PolicyRegistrationLookup); ok {
		registration, found, err := registrations.PolicyRegistration(ctx, req.WorkID, st.Work.ConfigRevision)
		if err != nil {
			return CommandResult{}, fmt.Errorf("check policy registration: %w", err)
		}
		if found && registration.RefusalCode != "" {
			return CommandResult{}, fmt.Errorf("policy registration for work %q revision %q was refused by Core (%s); scheduling is paused until you recover it with `workcore register --work %s --owner %s --config-revision <fresh-revision> --expect-revision <current-Core-revision> --expect-policy-digest 'sha256:<current-Core-digest>' --cooperator-turns-per-hour %d --command-id <new-command-id>` using the authoritative Core predecessor and a new command id", req.WorkID, st.Work.ConfigRevision, registration.RefusalCode, req.WorkID, st.Work.OwnerID, registration.Change.CooperatorTurnsPerHour)
		}
		if found && registration.Digest == "" {
			return CommandResult{State: st}, nil
		}
	}
	slots, err := uc.reserve(ctx, st)
	if err != nil {
		return CommandResult{}, err
	}
	cmdID, err := uc.ids.NewID()
	if err != nil {
		return CommandResult{}, fmt.Errorf("new command id: %w", err)
	}
	in := work.ScheduleInput{CommandRef: cmdID, Origin: req.Origin, ParticipantID: req.ParticipantID, Attempts: slots}
	if st.Work.Coop && uc.journal != nil {
		if in.Events, err = uc.observedEvents(ctx, req.WorkID, st.ObservationReads()); err != nil {
			return CommandResult{}, err
		}
	}
	if uc.docs != nil {
		in.RepoDocs = uc.docs.RepoDocs(ctx, req.WorkID)
	}
	if uc.tools != nil {
		in.RoleTools = uc.tools.RoleToolNotes(ctx, st)
	}
	if len(slots) > 0 {
		var combine string
		in.Interrupted, in.EndedRuns, combine = uc.interrupted.Prepare(ctx, st, nowMs(uc.clock))
		in.RoleTools = withCombineNote(st, in.RoleTools, combine)
	}
	if slices.ContainsFunc(st.Items, func(it work.Item) bool { return it.State == work.ItemReady || it.State == work.ItemAccepted }) {
		in.Team = teamFacts(ctx, uc.team, uc.stack, uc.runs, req.WorkID)
	}
	if st.Work.Coop {
		// Only a work whose Core announced cooperation carries the time: it stamps the attempts into the journal, which a
		// Core that predates cooperation never sees, and the hourly limit of inbox turns is a limit of that work alone.
		in.NowMs = nowMs(uc.clock)
		if uc.deliveryChecks != nil && (req.ParticipantID == "" || req.ParticipantID == st.Work.RepresentativeID) {
			if id := st.ProjectDeliveryReviewCandidate(in.NowMs); id != "" {
				in.DeliveryReviewItem = id
				in.DeliveryReviewWatermark = st.Project.DeliveryReviewWatermark()
				in.DeliveryReview = uc.deliveryChecks.observeProjectDelivery(ctx, st, in.NowMs, true)
			}
		}
	}
	var facts projectFacts
	if st.Resource != nil {
		ctx = projectRead(ctx, uc.store, uc.audience, req.WorkID, nowMs(uc.clock), &facts)
	}
	var posted []work.Outgoing
	var held, projectPeerPaths []string
	p, err := bind("Schedule", in, "", func(s work.State) (work.State, []work.Event, []work.Outgoing, error) {
		if s.Work.ConfigRevision != st.Work.ConfigRevision {
			return s, nil, nil, nil
		}
		cmd := in
		cmd.Held = held
		cmd.ProjectConditions = facts.memory.Conditions
		cmd.ProjectPeerPaths = projectPeerPaths
		next, events, outs, err := s.Schedule(cmd)
		posted = outs
		return next, events, outs, err
	})
	if err != nil {
		return CommandResult{}, err
	}
	p = p.settle(settleEnv{ref: cmdID, origin: req.Origin, nowMs: nowMs(uc.clock)})
	apply := uc.store.Apply
	if h, ok := uc.store.(heldApplier); ok {
		// The items the local assistant lane claimed are read in the transaction of the schedule (IMPL-083 phase 4 L4W).
		apply = func(ctx context.Context, workID, commandID, fingerprint string, fn workstate.Transition) (workstate.Receipt, work.State, error) {
			return h.ApplyHeld(ctx, workID, commandID, fingerprint, func(items, paths []string) {
				held, projectPeerPaths = items, paths
			}, fn)
		}
	}
	res, err := commitVia(ctx, apply, req.WorkID, cmdID, p)
	if err == nil && res.Receipt.Applied {
		uc.noteQueued(ctx, req.WorkID, in.Attempts, posted)
	}
	return res, err
}

// noteQueued reports the queued stage of each execute request that a schedule posted, with the attempt that its slot names.
func (uc *Schedule) noteQueued(ctx context.Context, workID string, slots []work.AttemptSlot, posted []work.Outgoing) {
	if uc.stage == nil {
		return
	}
	attempts := make(map[string]string, len(slots))
	for _, s := range slots {
		attempts[s.ExecutionRequestID] = s.AttemptID
	}
	for _, o := range posted {
		if o.Kind != work.OutgoingExecute {
			continue
		}
		uc.stage(ctx, TurnStage{Surface: "work", Route: "work", Stage: "queued", Attrs: []slog.Attr{
			slog.String("work_id", workID),
			slog.String("attempt_id", attempts[o.ExecutionRequestID]),
			slog.String("execution_request_id", o.ExecutionRequestID),
		}})
	}
}

// reserve returns one attempt slot for each Bridge run key the work holds, at most the number of participants times the parallel limit of
// each. A Work Core holds no route of gets no slot (IMPL-084 phase 2-2g): Core refuses a run without its grant, so no run id is minted for it.
func (uc *Schedule) reserve(ctx context.Context, st work.State) ([]work.AttemptSlot, error) {
	w := st.Work
	n := max(len(w.Participants)*w.Limits.MaxParallelPerParticipant, 0)
	if n == 0 {
		return nil, nil
	}
	keys, routed, err := uc.routedKeys(ctx, st, n)
	if err != nil {
		return nil, err
	}
	if !routed {
		if uc.first.markLogged(w.ID) {
			uc.log.InfoContext(ctx, "work has no route: it gets no run slots until Core opens its route", slog.String("work_id", w.ID))
		}
		return nil, nil
	}
	slots := make([]work.AttemptSlot, 0, len(keys))
	for _, key := range keys {
		attemptID, err := uc.ids.NewID()
		if err != nil {
			return nil, fmt.Errorf("new attempt id: %w", err)
		}
		slots = append(slots, work.AttemptSlot{AttemptID: attemptID, ExecutionRequestID: key})
	}
	return slots, nil
}

// routedKeys returns up to n Bridge run keys of a routed Work (IMPL-083 phase 4 L1), and false for a Work that has no route. A Work Workcore
// holds no route of asks Core for its first Bridge grant (firstBridgeKeys); when the stored grants of a routed Work hold fewer than n
// free keys it asks Core for the next grant once. A Work Core no longer routes, or a grant that cannot be had now, leaves it with the
// keys it has: never with a random id, which Core refuses for a routed Work.
func (uc *Schedule) routedKeys(ctx context.Context, st work.State, n int) (keys []string, routed bool, err error) {
	w := st.Work
	routes, ok := uc.store.(workstate.BridgeRoutes)
	if !ok || n == 0 {
		return nil, false, nil
	}
	epoch, routed, err := routes.WorkRouteEpoch(ctx, w.ID)
	if err != nil {
		return nil, false, err
	}
	if !routed {
		return uc.firstBridgeKeys(ctx, routes, st, n)
	}
	uc.first.forget(w.ID)
	keys, err = routes.BridgeKeys(ctx, w.ID, epoch, n)
	if err != nil || len(keys) >= n || uc.grants == nil {
		return keys, true, err
	}
	grant, found, err := uc.grants.BridgeGrant(ctx, w)
	if err != nil {
		return nil, true, fmt.Errorf("bridge grant of work %q: %w", w.ID, err)
	}
	if !found {
		return keys, true, nil
	}
	if grant.Route != workleasev1.RouteBridge || grant.Scope.WorkID != w.ID || grant.Scope.RouteEpoch < epoch {
		return nil, true, fmt.Errorf("bridge grant of work %q: %w", w.ID, workleasev1.ErrInvalid)
	}
	// A grant of a later epoch moves the Work to the route Core rotated it to (IMPL-083 phase 4); the journal refuses it while a local attempt
	// of the earlier epoch is open, and the keys of the earlier epoch stay what the Work has.
	if err := routes.SaveBridgeGrant(ctx, grant); err != nil {
		return keys, true, fmt.Errorf("save the bridge grant of work %q: %w", w.ID, err)
	}
	keys, err = routes.BridgeKeys(ctx, w.ID, grant.Scope.RouteEpoch, n)
	return keys, true, err
}

// observedEvents reads the parts of the journal of the work that the observations need. The journal is append-only, so the
// events read before the transaction are the events the state of the transaction names; an event past the end of a range is
// dropped here, and the domain shows only the events of each range, from where it stops, without a gap.
func (uc *Schedule) observedEvents(ctx context.Context, workID string, reads []work.EventRead) ([]work.ObservedEvent, error) {
	var out []work.ObservedEvent
	for _, r := range reads {
		evs, err := uc.journal.JournalEvents(ctx, workID, r.From, r.Limit)
		if err != nil {
			return nil, fmt.Errorf("read the events of work %q for observation %q: %w", workID, r.ItemID, err)
		}
		for _, e := range evs {
			if e.Seq < r.From || e.Seq > r.To {
				continue
			}
			out = append(out, work.ObservedEvent{Seq: e.Seq, Kind: work.EventKind(e.Kind), ItemID: e.ItemID, Origin: threadcore.Origin(e.Origin), At: e.At})
		}
	}
	return out, nil
}
