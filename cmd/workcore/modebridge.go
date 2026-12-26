package main

import (
	"context"
	"fmt"
	"slices"

	"github.com/shanja-glinka/agent-threads/services/main/internal/platform/machinehttp"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workleasev1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/workbridge"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/workruntime"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// folderModes reads the folder mode of a work from the local store, and stores the container id Core gives a work. The
// path is read by the store and dropped at once: nothing but the mode crosses this boundary.
type folderModes interface {
	Folder(ctx context.Context, workID string) (path, mode string, found bool, err error)
	SetContainerID(ctx context.Context, workID, containerID string) error
}

// coopRecorder is the part of the local store that records the cooperation of Core for a work; the store has it, and a
// test double of folderModes may lack it.
type coopRecorder interface {
	SetCoop(ctx context.Context, workID string) error
	SetServiceLimits(ctx context.Context, workID string, limits work.Limits) error
}

// filesOutRecorder is the part of the local store that records that Core takes the files of the texts of agents for a work.
type filesOutRecorder interface {
	SetFilesOut(ctx context.Context, workID string) error
}

// resourcesRecorder is the part of the local store that records that Core knows the action schema coop2 and the resource of a work.
type resourcesRecorder interface {
	SetResources(ctx context.Context, workID string) error
}

// decisionsRecorder is the part of the local store that records that Core reads the journal of decisions and knows the action schema coop3 of a work.
type decisionsRecorder interface {
	SetDecisions(ctx context.Context, workID string) error
}

// handoffRecorder is the part of the local store that records that Core knows the action schemas v3 and coop4, whose turns leave a handoff (IMPL-072).
type handoffRecorder interface {
	SetHandoff(ctx context.Context, workID string) error
}

// engineerRecorder records the engineering contract confirmed by Core.
type engineerRecorder interface {
	SetEngineer(ctx context.Context, workID string) error
}

// taskSessionRecorder is the part of the local store that records that Core carries the session of a task (IMPL-072 A1).
type taskSessionRecorder interface {
	SetTaskSession(ctx context.Context, workID string) error
}

// modeBridge is the work bridge of this computer with the folder mode of each work (IMPL-067 B4 item 10, D-113). The
// bridge sends one mode per registration and takes it as an option, so one bridge exists for each mode and a registration
// goes through the one that matches the stored mode of its work. A work with no stored folder row registers with no
// mode, as before B4. Every other call is independent of the mode and goes through the first bridge. Only the mode
// reaches Core; the folder path stays in the local store.
type modeBridge struct {
	plain  *workbridge.Bridge
	byMode map[string]*workbridge.Bridge
	modes  folderModes
}

var (
	_ workstate.Executor   = (*modeBridge)(nil)
	_ workstate.Registrar  = (*modeBridge)(nil)
	_ workstate.Projector  = (*modeBridge)(nil)
	_ workstate.FolderLink = (*modeBridge)(nil)

	_ workruntime.BridgeGrants = (*modeBridge)(nil)
)

// newModeBridge builds the bridges over one signed client.
// extra options, such as the creation attempts of a registration, apply to every bridge.
func newModeBridge(client *machinehttp.Client, hostID string, states workbridge.StateLoader, modes folderModes, extra ...workbridge.Option) (*modeBridge, error) {
	// Every confirmed registration stores the container id of its answer, so the host worker can ask for the folder of a
	// run by it (N6). A repeated registration stores the same id again.
	sink := workbridge.WithContainerSink(modes.SetContainerID)
	opts := []workbridge.Option{sink}
	if recorder, ok := modes.(coopRecorder); ok {
		// The limits of the policy Core froze are stored from the answer to the first registration of the work, before its
		// cooperation (K120); the cooperation of Core is stored per work from the same answer (K117).
		opts = append(opts, workbridge.WithServiceLimitsSink(func(ctx context.Context, workID string, l workbridgev1.ServiceLimits) error {
			return recorder.SetServiceLimits(ctx, workID, work.Limits{
				InboxTurnsPerHour: l.InboxTurnsPerHour, ReconsiderMinMs: l.ReconsiderMinMs, ReconsiderMaxMs: l.ReconsiderMaxMs,
				ContinuesPerItem: l.ContinuesPerItem, ProviderDeferralMs: l.ProviderDeferralMs,
				CooperatorTurnsPerHour: l.CooperatorTurnsPerHour, NoProgressTurns: l.NoProgressTurns,
				AmbientTurnsPerHour: l.AmbientTurnsPerHour, AnswerWindowMs: l.AnswerWindowMs,
				SessionBudgetTokens: l.SessionBudgetTokens, SessionPressurePercent: l.SessionPressurePercent,
				SessionParticipants: workstate.SessionSettings(l.SessionParticipants),
			})
		}), workbridge.WithCoreCapabilitiesSink(func(ctx context.Context, workID string, caps []string) error {
			if out, ok := modes.(filesOutRecorder); ok && slices.Contains(caps, workbridgev1.CapabilityWorkFilesOutV1) {
				if err := out.SetFilesOut(ctx, workID); err != nil {
					return err
				}
			}
			if res, ok := modes.(resourcesRecorder); ok && slices.Contains(caps, workbridgev1.CapabilityWorkResourcesCoreV1) {
				if err := res.SetResources(ctx, workID); err != nil {
					return err
				}
			}
			// Core names work_decisions_v1 in the answer to a work only when that work froze version 7 of the cooperator prompt, so a repeated
			// registration of an older work never turns the journal on for it (IMPL-071, D-147).
			if peer, ok := modes.(interface {
				SetProjectMemory(context.Context, string) error
			}); ok && slices.Contains(caps, workbridgev1.CapabilityWorkProjectMemoryV1) {
				if err := peer.SetProjectMemory(ctx, workID); err != nil {
					return err
				}
			}
			if dec, ok := modes.(decisionsRecorder); ok && slices.Contains(caps, workbridgev1.CapabilityWorkDecisionsCoreV1) {
				if err := dec.SetDecisions(ctx, workID); err != nil {
					return err
				}
			}
			// Core names work_handoff_v1 in the answer to a work only when that work froze version 8 of the cooperator prompt, so a repeated registration of
			// an older work never turns the handoff on for it (IMPL-072, D-148).
			if hof, ok := modes.(handoffRecorder); ok && slices.Contains(caps, workbridgev1.CapabilityWorkHandoffCoreV1) {
				if err := hof.SetHandoff(ctx, workID); err != nil {
					return err
				}
			}
			if eng, ok := modes.(engineerRecorder); ok && slices.Contains(caps, workbridgev1.CapabilityWorkEngineerV1) {
				if err := eng.SetEngineer(ctx, workID); err != nil {
					return err
				}
			}
			// work_exchange_v1 is not taken from the answer to a registration: Core announces the exchange of a work only in its answer about the
			// audience of the work (work:exchange-audience), which Deliver asks and records (IMPL-072 A8, D-148 item 9).
			if ts, ok := modes.(taskSessionRecorder); ok && slices.Contains(caps, workbridgev1.CapabilityWorkTaskSessionCoreV1) {
				if err := ts.SetTaskSession(ctx, workID); err != nil {
					return err
				}
			}
			if !slices.Contains(caps, workbridgev1.CapabilityWorkCoop) {
				return nil
			}
			return recorder.SetCoop(ctx, workID)
		}))
	}
	plain, err := workbridge.New(client, hostID, states, append(slices.Clone(opts), extra...)...)
	if err != nil {
		return nil, err
	}
	m := &modeBridge{plain: plain, byMode: map[string]*workbridge.Bridge{}, modes: modes}
	for _, mode := range []string{workbridgev1.WorkspaceNone, workbridgev1.WorkspaceRead, workbridgev1.WorkspaceWrite} {
		if m.byMode[mode], err = workbridge.New(client, hostID, states, append(append(slices.Clone(opts), workbridge.WithWorkspaceMode(mode)), extra...)...); err != nil {
			return nil, err
		}
	}
	return m, nil
}

// bridgeFor returns the bridge that registers the work with its stored mode.
func (m *modeBridge) bridgeFor(ctx context.Context, workID string) (*workbridge.Bridge, error) {
	_, mode, found, err := m.modes.Folder(ctx, workID)
	if err != nil {
		return nil, fmt.Errorf("read folder mode of work %q: %w", workID, err)
	}
	if !found {
		return m.plain, nil
	}
	b, ok := m.byMode[mode]
	if !ok {
		return nil, fmt.Errorf("work %q has the unknown folder mode %q", workID, mode)
	}
	return b, nil
}

// Register registers the work with its folder mode.
func (m *modeBridge) Register(ctx context.Context, w work.Work) error {
	b, err := m.bridgeFor(ctx, w.ID)
	if err != nil {
		return err
	}
	return b.Register(ctx, w)
}

// Rebind registers the work for this host as the owner's explicit move, with its folder mode.
func (m *modeBridge) Rebind(ctx context.Context, w work.Work) error {
	b, err := m.bridgeFor(ctx, w.ID)
	if err != nil {
		return err
	}
	return b.Rebind(ctx, w)
}

// BridgeGrant asks Core for the next Bridge grant of a routed work, with its folder mode (IMPL-083 phase 4 L1).
func (m *modeBridge) BridgeGrant(ctx context.Context, w work.Work) (workleasev1.RouteGrant, bool, error) {
	b, err := m.bridgeFor(ctx, w.ID)
	if err != nil {
		return workleasev1.RouteGrant{}, false, err
	}
	return b.BridgeGrant(ctx, w)
}

// Start submits the attempt.
func (m *modeBridge) Start(ctx context.Context, req work.Outgoing) (workstate.ExecutionReport, error) {
	return m.plain.Start(ctx, req)
}

// Status asks Core for one execution request.
func (m *modeBridge) Status(ctx context.Context, id string) (workstate.ExecutionReport, error) {
	return m.plain.Status(ctx, id)
}

// Cancel asks Core to stop one execution request.
func (m *modeBridge) Cancel(ctx context.Context, id string) (workstate.ExecutionReport, error) {
	return m.plain.Cancel(ctx, id)
}

// PushEvents sends consecutive events of one work.
func (m *modeBridge) PushEvents(ctx context.Context, workID string, events []workstate.JournalEvent) (workstate.PushAnswer, error) {
	return m.plain.PushEvents(ctx, workID, events)
}

var _ workstate.PushStallReporter = (*modeBridge)(nil)

// ReportPushStall records the stall of a work for the command poll of the plain bridge.
func (m *modeBridge) ReportPushStall(stall workstate.PushStall) { m.plain.ReportPushStall(stall) }

// ClearPushStall forgets the stall of a work.
func (m *modeBridge) ClearPushStall(workID string) { m.plain.ClearPushStall(workID) }

// PollCommands leases site commands.
func (m *modeBridge) PollCommands(ctx context.Context, limit int) ([]workstate.SiteCommand, error) {
	return m.plain.PollCommands(ctx, limit)
}

// WaitRuns waits for changes to the computer's Work runs.
func (m *modeBridge) WaitRuns(ctx context.Context, runs []workbridgev1.RunToken, waitMS int) ([]workbridgev1.RunToken, error) {
	return m.plain.WaitRuns(ctx, runs, waitMS)
}

// AckCommand reports the outcome of one leased command.
func (m *modeBridge) AckCommand(ctx context.Context, ack workstate.CommandAck) error {
	return m.plain.AckCommand(ctx, ack)
}

// PollFolders fetches the folder requests waiting for this host (IMPL-070, D-127).
func (m *modeBridge) PollFolders(ctx context.Context, limit int) (workstate.FolderPoll, error) {
	return m.plain.PollFolders(ctx, limit)
}

// AnswerFolder delivers the answer to one folder request.
func (m *modeBridge) AnswerFolder(ctx context.Context, a workstate.FolderAnswer) error {
	return m.plain.AnswerFolder(ctx, a)
}
