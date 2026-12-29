package workruntime

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/workrole"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workv1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// Defaults of the limits of a work registered from an assembly, which names the review rounds only.
const (
	DefaultMaxParallelPerParticipant = 1
	DefaultMaxAttempts               = 3
)

// AssemblySource fetches the owner's assembly revision from Core (route work:assembly). The revision belongs to the
// owner of the signing host; another owner's revision is absent from the answer like an unknown one. workID names the
// work the computer registers or updates with the revision (IMPL-071, D-138), and is empty when it asks for no work: Core
// then decides the take-over role of the answer by the announcement of the computer, and with a work by the cooperator
// prompt that work froze.
type AssemblySource interface {
	Assembly(ctx context.Context, workID, revision string) (workbridgev1.AssemblyResponse, error)
}

// RegisterAssemblyRequest registers a work from the assembly revision Revision (B4 item 4). OwnerID is the owner of the
// work on this computer. Workspace is the work folder path and may be empty. MaxParallel and MaxAttempts are the
// limits of the work and default to DefaultMaxParallelPerParticipant and DefaultMaxAttempts when zero.
type RegisterAssemblyRequest struct {
	Trial     work.TeamTrial
	WorkID    string
	CommandID string
	OwnerID   string
	Revision  string
	Workspace string
	// ChosenWorkspaceMode is the mode the owner selected for Workspace before a creation. Empty preserves direct
	// registration semantics; when set, it is checked with the stored folder in the registration transaction.
	ChosenWorkspaceMode string
	MaxParallel         int
	MaxAttempts         int
	// NoService leaves the service participants of the assembly answer out of the composition of a FIRST registration (IMPL-067
	// 10G-S, V3): the creation of the work froze the switch "Cooperation" off. A work that is registered already keeps the
	// service participants it holds, whatever this says.
	NoService bool
}

// RegisterAssembly registers a work with the composition of an assembly revision. The configuration revision of the
// work is the id of the assembly revision; the participants with their roles and default roles, the representative,
// the role policy and the review rounds come from the assembly. When a role of the assembly uses a folder and a path is
// given, the path is checked (CheckFolder) and stored on this computer, and the work registers with Core with the mode
// only. A folder is ignored when no role uses one. Registering the same assembly again is a replay.
//
// A work that is registered already takes a new revision of its assembly as a re-registration (AFD A3): the owner adds
// a participant or changes a role, the work core fetches the new revision from Core and applies it with
// work.State.Reconfigure, and the new revision is registered with Core beside the old one. The attempts scheduled before keep
// their snapshot and are resent with the old revision (B4 N3). The folder of the work does not change unless the
// request names a path again.
//
// The folder, the state, the journal and the receipt of a registration are one transaction of the store
// (FolderStore.ApplyWithFolder), so a registration that is recorded has its folder, one that failed has neither, and a
// replay finds its receipt and moves nothing. The check of a folder against the folders of the other works is made in
// that transaction, and registrations also run one at a time under one mutex, because the store owns its data
// directory through a process lock and nothing else writes the folders (D10).
type RegisterAssembly struct {
	assemblies AssemblySource
	register   *RegisterWork
	store      workstate.Store
	folders    FolderStore
	policy     FolderPolicy
	tools      workstate.RoleToolStore
	names      ParticipantNames
	mu         sync.Mutex
}

// WithRoleTools makes the registration keep the tools of the roles its assembly carries (IMPL-070 B5a, D-129): after the work is
// registered the store holds exactly the tools of this revision, for the owner to decide on and the agents to call. Without it
// the tools of the answer are ignored and the roles work without them.
func (uc *RegisterAssembly) WithRoleTools(tools workstate.RoleToolStore) *RegisterAssembly {
	uc.tools = tools
	return uc
}

// NewRegisterAssembly wires the scenario to the assembly source, the registration, the store of the works, the folder
// store and the policy of the folder check.
func NewRegisterAssembly(assemblies AssemblySource, register *RegisterWork, store workstate.Store, folders FolderStore, policy FolderPolicy) *RegisterAssembly {
	return &RegisterAssembly{assemblies: assemblies, register: register, store: store, folders: folders, policy: policy}
}

// ErrRegistrationPending reports a re-registration that waits for the registration of the previous revision to reach
// Core. Delivery registers the revision the store holds when it runs, so a revision whose attempt is scheduled while
// its registration is still queued would never reach Core. The owner repeats the command after the work core delivered
// it. A repeat of a command that was applied before is answered from its receipt and never gets this error.
var ErrRegistrationPending = errors.New("workruntime: the registration of the current revision is not delivered to Core yet")

// ErrHistoricalPolicyRevision reports a new assembly command that would reactivate a revision from before the latest
// confirmed explicit policy change, whose immutable Core row may carry an older service-policy digest.
var ErrHistoricalPolicyRevision = errors.New("workruntime: a historical assembly revision is superseded by the confirmed service policy; register a fresh assembly revision")

// Execute fetches the assembly, checks the folder and registers the work, or re-registers it with a new revision, in
// one transaction with the folder. A folder is refused with a *FolderError that names no path. A conflict of a
// re-registration, such as a removed participant who has an unfinished item, comes back with the reason as an error
// that matches work.ErrConflict.
func (uc *RegisterAssembly) Execute(ctx context.Context, req RegisterAssemblyRequest) (CommandResult, error) {
	if err := checkIDs(req.WorkID, req.CommandID); err != nil {
		return CommandResult{}, err
	}
	if req.OwnerID == "" || req.Revision == "" || len(req.OwnerID) > workv1.MaxIDBytes || len(req.Revision) > workbridgev1.MaxRevisionBytes {
		return CommandResult{}, fmt.Errorf("%w: an assembly registration needs an owner and a revision within their bounds", work.ErrInvalid)
	}
	asm, err := uc.assemblies.Assembly(ctx, req.WorkID, req.Revision)
	if err != nil {
		return CommandResult{}, fmt.Errorf("fetch assembly revision: %w", err)
	}
	if asm.Revision != req.Revision {
		return CommandResult{}, errors.New("the assembly answer is for another revision")
	}
	w, mode, err := workOfAssembly(asm, req)
	if err != nil {
		return CommandResult{}, err
	}
	uc.mu.Lock()
	defer uc.mu.Unlock()
	st, loadErr := uc.store.Load(ctx, req.WorkID)
	registered := loadErr == nil
	if loadErr != nil && !errors.Is(loadErr, workstate.ErrUnknownWork) {
		return CommandResult{}, fmt.Errorf("load work %q: %w", req.WorkID, loadErr)
	}
	if registered && (req.Trial.Active() && !sameTrial(req.Trial, st.Trial) || st.Trial.Active() && req.Workspace != "" && req.CommandID != creationCommandPrefix+req.WorkID) {
		return CommandResult{}, fmt.Errorf("%w: a trial cannot change its copy", work.ErrForbidden)
	}
	if req.NoService && !registered {
		asm.Service = nil
	}
	service, err := serviceParticipants(asm, st, registered)
	if err != nil {
		return CommandResult{}, err
	}
	w.Participants = append(w.Participants, service...)
	// A repeated registration must fingerprint exactly as it did on the original computer.
	// In particular, installing a newer binary never switches on the flow of an existing work.
	for i := range w.Roles {
		switch {
		case registered && st.Work.ConfigRevision == req.Revision:
			for _, prior := range st.Work.Roles {
				if prior.Key == w.Roles[i].Key {
					// Core may name more commands to a newer program, a check of the batch among them.
					w.Roles[i].DevelopmentStep, w.Roles[i].BatchCheck = prior.DevelopmentStep, prior.BatchCheck
					break
				}
			}
		case len(service) > 0:
			w.Roles[i].DevelopmentStep = asm.Roles[i].DevelopmentStep
		}
	}
	plan, err := uc.prepareFolder(ctx, req, mode)
	if err != nil {
		return CommandResult{}, err
	}
	w.Limits = serviceLimits(st, registered, w.Limits)
	w, err = uc.replayLimits(ctx, req, w, plan)
	if err != nil {
		return CommandResult{}, err
	}
	step := FolderStep{Folders: uc.folders, ValidateSelection: plan.validateSelection}
	switch {
	case plan.path != "":
		step.Mode, step.Check = plan.mode, plan.check(req.Workspace, uc.policy)
	case !registered:
		step.Mode = workbridgev1.WorkspaceNone
	}
	step.Guard = func(ctx context.Context, history workstate.PolicyRevisionHistoryReader, queued bool) error {
		return uc.policyRevisionGuard(ctx, history, req.WorkID, req.Revision, queued)
	}
	res, err := uc.register.ExecuteWithFolder(ctx, RegisterWorkRequest{
		CommandID: req.CommandID, Origin: threadcore.OriginHuman, Work: w, Reconfigure: true,
		FolderToken: plan.token, FolderMode: plan.mode, Trial: req.Trial,
	}, step)
	if err != nil {
		return res, uc.explain(ctx, req.WorkID, w, res, err)
	}
	if uc.tools != nil {
		// The registration is committed; a failure here is returned so the command is repeated, which replays the
		// registration and stores the tools again.
		if err := uc.storeTools(ctx, req.WorkID, asm); err != nil {
			return res, err
		}
	}
	if uc.names != nil {
		if err := uc.names.ReplaceParticipantNames(ctx, req.WorkID, namesOf(asm)); err != nil {
			return res, fmt.Errorf("store the names of the participants: %w", err)
		}
	}
	return res, nil
}

// storeTools keeps the tools of asm for the work, and the work for [RegisterAssembly.RefreshTools] when Core did not say who wrote them.
func (uc *RegisterAssembly) storeTools(ctx context.Context, workID string, asm workbridgev1.AssemblyResponse) error {
	tools, marks := roleToolsOf(asm)
	if err := uc.tools.ReplaceRoleTools(ctx, workID, tools, marks...); err != nil {
		return fmt.Errorf("store the tools of the roles: %w", err)
	}
	return uc.tools.SetRoleToolsStale(ctx, workID, !asm.ToolsClassified)
}

// RefreshTools reads the tools of the roles again for the works that were registered without Core saying who wrote them (D-233 item 5): Core withholds
// the commands of other people from a program that cannot ask before it runs one, so after an update they come into the works that already run. A work
// whose answer still says nothing, because Core has not heard of the new program yet, stays for the next pass.
func (uc *RegisterAssembly) RefreshTools(ctx context.Context) error {
	if uc.tools == nil {
		return nil
	}
	works, err := uc.tools.StaleRoleTools(ctx, "")
	if err != nil {
		return err
	}
	for _, w := range works {
		if err := uc.refreshTools(ctx, w); err != nil {
			return fmt.Errorf("refresh the tools of work %q: %w", w.WorkID, err)
		}
	}
	return nil
}

func (uc *RegisterAssembly) refreshTools(ctx context.Context, w workstate.WorkRevision) error {
	asm, err := uc.assemblies.Assembly(ctx, w.WorkID, w.Revision)
	if refused, ok := errors.AsType[*workstate.RefusedError](err); ok {
		if refused.Reason != string(wire.CodeNotFound) {
			return nil
		}
		// Core knows no such revision: the work keeps what it holds.
		return uc.tools.SetRoleToolsStale(ctx, w.WorkID, false)
	}
	if err != nil {
		return err
	}
	if asm.Revision != w.Revision || !asm.ToolsClassified {
		return nil
	}
	uc.mu.Lock()
	defer uc.mu.Unlock()
	// A registration of another revision may have come meanwhile: it stored the tools of its own.
	if now, err := uc.tools.StaleRoleTools(ctx, w.WorkID); err != nil || !slices.Contains(now, w) {
		return err
	}
	return uc.storeTools(ctx, w.WorkID, asm)
}

// roleToolsOf returns the tools the assembly carries by role key, as the domain reads them. A role whose tools do not pass the
// rules of form again is left without any: the host never keeps a tool the rules refuse (fail closed).
func roleToolsOf(asm workbridgev1.AssemblyResponse) (map[string][]workrole.Tool, []workstate.RoleToolKey) {
	out := map[string][]workrole.Tool{}
	var marks []workstate.RoleToolKey
	for _, r := range asm.Roles {
		if len(r.Tools) == 0 {
			continue
		}
		tools := make([]workrole.Tool, 0, len(r.Tools))
		for _, t := range r.Tools {
			dt := workrole.Tool{
				Name: t.Name, Purpose: t.Purpose, WhenToUse: t.WhenToUse, Command: t.Command, ChangesState: t.ChangesState,
				ChecksResult: t.ChecksResult, ChecksBatch: t.ChecksBatch, ImageOutputVersion: t.ImageOutputVersion, Variables: t.Variables,
			}
			for _, a := range t.Arguments {
				dt.Arguments = append(dt.Arguments, workrole.ToolArgument{Name: a.Name, Description: a.Description, Required: a.Required})
			}
			tools = append(tools, dt)
		}
		checked, err := workrole.ValidateTools(tools)
		if err != nil {
			continue
		}
		out[r.Key] = checked
		for _, t := range r.Tools {
			if t.Foreign == nil || *t.Foreign {
				marks = append(marks, workstate.RoleToolKey{RoleKey: r.Key, Name: t.Name, Unclassified: t.Foreign == nil})
			}
		}
	}
	return out, marks
}

// policyRevisionGuard reports whether revision predates the latest confirmed policy-only revision in the durable Work
// configuration journal. Both histories come from the registration transaction, so a policy ACK cannot race activation.
// Stored receipt replays skip the guard.
func (uc *RegisterAssembly) policyRevisionGuard(ctx context.Context, history workstate.PolicyRevisionHistoryReader, workID, revision string, queued bool) error {
	if history == nil {
		if queued {
			return ErrRegistrationPending
		}
		return nil
	}
	revisions, err := history.WorkConfigRevisions(ctx, workID)
	if err != nil {
		return fmt.Errorf("read work configuration history: %w", err)
	}
	if len(revisions) > 0 && revisions[len(revisions)-1] == revision {
		return nil
	}
	if queued {
		return ErrRegistrationPending
	}
	policyOutcomes, err := history.PolicyRegistrationHistory(ctx, workID)
	if err != nil {
		return fmt.Errorf("read policy registration history: %w", err)
	}
	var policyRevision string
	for _, outcome := range policyOutcomes {
		if outcome.Digest != "" {
			policyRevision = outcome.Revision
		}
	}
	if policyRevision == "" {
		return nil
	}
	policyPosition, requestPosition := -1, -1
	for i, candidate := range revisions {
		if candidate == policyRevision {
			policyPosition = i
		}
		if candidate == revision {
			requestPosition = i
		}
	}
	if policyPosition < 0 {
		return errors.New("workruntime: confirmed policy revision is missing from configuration history")
	}
	if requestPosition >= 0 && requestPosition <= policyPosition {
		return ErrHistoricalPolicyRevision
	}
	return nil
}

// replayLimits first matches the complete current payload, then historical service-policy limits and the pre-grant
// encoding against the immutable receipt. Only that legacy encoding omits RoleGrants; a receipt that included known
// grants still requires them to match. Assembly options, composition, folder and authority cannot be replaced.
func (uc *RegisterAssembly) replayLimits(ctx context.Context, req RegisterAssemblyRequest, w work.Work, plan folderPlan) (work.Work, error) {
	reader, ok := uc.store.(workstate.WorkRegistrationReplayReader)
	if !ok {
		return w, nil
	}
	receipt, history, err := reader.RegistrationReplayLimits(ctx, req.WorkID, req.CommandID)
	if err != nil || receipt.Fingerprint == "" {
		return w, err
	}
	for _, legacyGrants := range []bool{false, true} {
		for _, limits := range append([]work.Limits{w.Limits}, history...) {
			candidate := w
			candidate.Limits = serviceLimits(work.State{Work: work.Work{Limits: limits}}, true, w.Limits)
			if legacyGrants {
				candidate.Participants = append([]work.Participant(nil), w.Participants...)
				for i := range candidate.Participants {
					candidate.Participants[i].RoleGrants = nil
				}
			}
			in := work.RegisterWorkInput{CommandRef: req.CommandID, Origin: threadcore.OriginHuman, Work: candidate}
			digest, err := fingerprint("RegisterWork", registrationPayload(in, plan.token, plan.mode, req.Trial))
			if err != nil {
				return w, err
			}
			if digest == receipt.Fingerprint {
				return candidate, nil
			}
		}
	}
	return w, workstate.ErrFingerprintMismatch
}

// folderPlan is the folder an assembly registration asks for: its resolved path, the mode it is stored with, and the
// keyed token of the path the fingerprint carries. All three are empty or none when the request has no folder.
type folderPlan struct {
	path              string
	mode              string
	token             string
	validateSelection FolderSelectionCheck
}

// check returns the check the store runs in the transaction of the registration: the folder must still resolve to the
// path the fingerprint names, and must pass the policy against the folders of the other works. A folder that was
// swapped between the first check and the transaction is refused before anything is written.
func (p folderPlan) check(requested string, policy FolderPolicy) func([]string) (string, error) {
	return func(others []string) (string, error) {
		path, err := CheckFolder(requested, policy, others)
		if err != nil {
			return "", err
		}
		if path != p.path {
			return "", &FolderError{Reason: FolderChanged}
		}
		return path, nil
	}
}

// prepareFolder checks the folder of the request against the policy and the other works and returns the plan. A
// request without a path, or an assembly in which no role uses a folder, has no folder.
func (uc *RegisterAssembly) prepareFolder(ctx context.Context, req RegisterAssemblyRequest, mode string) (folderPlan, error) {
	plan := folderPlan{mode: workbridgev1.WorkspaceNone}
	if mode == workbridgev1.WorkspaceNone || req.Workspace == "" {
		if req.ChosenWorkspaceMode != "" {
			return plan, &FolderError{Reason: FolderMode}
		}
		return plan, nil
	}
	if req.ChosenWorkspaceMode != "" && !folderModeSufficient(req.ChosenWorkspaceMode, mode) {
		return plan, &FolderError{Reason: FolderMode}
	}
	others, err := uc.folders.OtherFolders(ctx, req.WorkID)
	if err != nil {
		return plan, err
	}
	path, err := CheckFolder(req.Workspace, uc.policy, others)
	if err != nil {
		return plan, err
	}
	token, err := uc.folders.FolderToken(ctx, path)
	if err != nil {
		return plan, fmt.Errorf("name the work folder: %w", err)
	}
	var validateSelection FolderSelectionCheck
	if req.ChosenWorkspaceMode != "" {
		validateSelection = func(chosenPath, chosenMode string, found bool) error {
			if !found || chosenPath != req.Workspace || chosenMode != req.ChosenWorkspaceMode || !folderModeSufficient(chosenMode, mode) {
				return &FolderError{Reason: FolderMode}
			}
			return nil
		}
	}
	return folderPlan{path: path, mode: mode, token: token, validateSelection: validateSelection}, nil
}

// explain returns the refusal of a registration with its reason. The store keeps a refusal as its code, so a
// conflict of a re-registration is run once more on the state to read why: the reason names ids of the work, never a
// path.
func (uc *RegisterAssembly) explain(ctx context.Context, workID string, w work.Work, res CommandResult, err error) error {
	if !errors.Is(err, work.ErrConflict) || res.Receipt.Replayed {
		return err
	}
	st, loadErr := uc.store.Load(ctx, workID)
	if loadErr != nil {
		return err
	}
	_, _, _, detail := st.Reconfigure(work.ReconfigureInput{CommandRef: res.Receipt.CommandID, Origin: threadcore.OriginHuman, Work: w})
	if detail == nil || !errors.Is(detail, work.ErrConflict) {
		return err
	}
	return detail
}

// workOfAssembly builds the work of an assembly revision and the folder mode its roles ask for: the widest mode any
// role of the assembly uses (write over read over none). A mode the contract does not know is refused.
func workOfAssembly(asm workbridgev1.AssemblyResponse, req RegisterAssemblyRequest) (work.Work, string, error) {
	w := work.Work{
		ID: req.WorkID, OwnerID: req.OwnerID, RepresentativeID: asm.RepresentativeID, ConfigRevision: asm.Revision,
		Limits: work.Limits{
			MaxParallelPerParticipant: orDefault(req.MaxParallel, DefaultMaxParallelPerParticipant),
			MaxAttempts:               orDefault(req.MaxAttempts, DefaultMaxAttempts),
			MaxReviewRounds:           asm.MaxReviewRounds,
		},
	}
	for _, p := range asm.Participants {
		var grants []work.RoleGrant
		if p.RoleGrants != nil {
			grants = make([]work.RoleGrant, len(p.RoleGrants))
			for i, grant := range p.RoleGrants {
				capabilities := append([]string{}, grant.Capabilities...)
				grants[i] = work.RoleGrant{Key: grant.Key, Workspace: grant.Workspace, Capabilities: capabilities}
			}
		}
		w.Participants = append(w.Participants, work.Participant{
			ID: p.ParticipantID, AgentID: p.AgentID, Roles: append([]string(nil), p.Roles...), DefaultRole: p.DefaultRole,
			RoleGrants: grants,
		})
	}
	// A role with a check of the batch among the tools the host keeps gates the acceptance of the batches of its parts (IMPL-072 A7.1);
	// a tool the rules of form refuse is not kept, so it gates nothing it could never pass.
	kept, _ := roleToolsOf(asm)
	for _, r := range asm.Roles {
		batch := slices.ContainsFunc(kept[r.Key], func(t workrole.Tool) bool { return t.ChecksBatch })
		w.Roles = append(w.Roles, work.RoleSpec{Key: r.Key, ReviewBy: r.ReviewBy, Duty: r.Duty, TakeoverBy: r.TakeoverBy, BatchCheck: batch})
	}
	mode := workbridgev1.WorkspaceNone
	for _, m := range assemblyFolderModes(asm) {
		if err := checkMode(m); err != nil && m != "" {
			return work.Work{}, "", err
		}
		mode = widerMode(mode, m)
	}
	return w, mode, nil
}

// Kinds of the service participants on the wire (workbridgev1.ServiceParticipant.Kind).
const (
	serviceKindCooperator = "cooperator"
	serviceKindAmbient    = "ambient"
)

// serviceParticipants returns the service participants a registration carries beside the team (IMPL-067 10D-2, K97).
// Core freezes their set with the first registration of a work and compares every later registration with it, so the
// host repeats the set it holds: a work that is registered already keeps exactly the service participants of its
// stored state, whatever the assembly answer says now (an old Core sends none and must not take them away; a work
// registered without them is not given them by a later revision). Only the first registration of a work reads the set
// from the answer. A service participant carries its kind and no role; the domain checks the id, the kind and the
// agent against each other (work.State.RegisterWork), and the representative is never one of them. The running
// position of a participant is not copied: Reconfigure keeps it.
func serviceParticipants(asm workbridgev1.AssemblyResponse, st work.State, registered bool) ([]work.Participant, error) {
	var out []work.Participant
	if registered {
		for _, p := range st.Work.Participants {
			if p.Kind.Service() {
				out = append(out, work.Participant{ID: p.ID, AgentID: p.AgentID, Kind: p.Kind})
			}
		}
		return out, nil
	}
	for _, s := range asm.Service {
		var kind work.ParticipantKind
		switch s.Kind {
		case serviceKindCooperator:
			kind = work.ParticipantCooperator
		case serviceKindAmbient:
			kind = work.ParticipantAmbient
		default:
			return nil, fmt.Errorf("%w: the assembly names a service participant of the unknown kind %q", work.ErrInvalid, s.Kind)
		}
		out = append(out, work.Participant{ID: s.ParticipantID, AgentID: s.AgentID, Kind: kind})
	}
	return out, nil
}

// serviceLimits returns the limits of a registration with the limits of the policy of the service participants the work
// already holds (IMPL-067 10E-0, K89, K120). Core freezes its policy with the first registration of a work and sends the
// frozen limits in the answer to that registration; the host records them from that answer (workbridge.WithServiceLimitsSink)
// and never from the assembly answer, which names the policy configured at the time and which Core may have changed before
// the registration. So a first registration carries none, and a work that is registered already repeats the limits of its
// stored state, whatever the assembly answer says now: Reconfigure replaces the configuration, and a new revision must not
// take them away.
func serviceLimits(st work.State, registered bool, l work.Limits) work.Limits {
	if !registered {
		return l
	}
	old := st.Work.Limits
	l.InboxTurnsPerHour, l.ReconsiderMinMs, l.ReconsiderMaxMs, l.ContinuesPerItem = old.InboxTurnsPerHour, old.ReconsiderMinMs, old.ReconsiderMaxMs, old.ContinuesPerItem
	l.ProviderDeferralMs, l.CooperatorTurnsPerHour, l.NoProgressTurns = old.ProviderDeferralMs, old.CooperatorTurnsPerHour, old.NoProgressTurns
	l.AmbientTurnsPerHour, l.AnswerWindowMs = old.AmbientTurnsPerHour, old.AnswerWindowMs
	l.SessionBudgetTokens, l.SessionPressurePercent = old.SessionBudgetTokens, old.SessionPressurePercent
	// The settings of single participants are the policy's as well (IMPL-072, D-148; review of 17 November): the entry of a participant the new
	// revision no longer has is kept and not applied (work.Limits.SessionParticipants).
	l.SessionParticipants = slices.Clone(old.SessionParticipants)
	return l
}

// assemblyFolderModes lists the folder modes the assembly asks for: the mode of each role and, for the team of a pool,
// the effective mode of each participant in each role it holds (IMPL-067 K25). Both are the effective values Core
// resolved, so a writing role whose holders only read asks for a read folder; the wider of the two sources decides, so
// an answer that disagrees with itself is read as needing more, never less.
func assemblyFolderModes(asm workbridgev1.AssemblyResponse) []string {
	modes := make([]string, 0, len(asm.Roles))
	for _, r := range asm.Roles {
		modes = append(modes, r.Workspace)
	}
	for _, p := range asm.Participants {
		for _, g := range p.RoleGrants {
			modes = append(modes, g.Workspace)
		}
	}
	return modes
}

// orDefault returns v, or def when v is not positive.
func orDefault(v, def int) int {
	if v > 0 {
		return v
	}
	return def
}

// widerMode returns the wider of two folder modes, write over read over none; an empty mode is none.
func widerMode(a, b string) string {
	rank := map[string]int{"": 0, workbridgev1.WorkspaceNone: 0, workbridgev1.WorkspaceRead: 1, workbridgev1.WorkspaceWrite: 2}
	if rank[b] > rank[a] {
		return b
	}
	return a
}
