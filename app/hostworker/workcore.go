package hostworker

import (
	"context"
	"runtime"
	"slices"
	"time"

	orch "github.com/shanja-glinka/agent-threads/services/main/internal/domain/orchestration"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workfilesv1"
)

// WorkCoreState is what the host knows of the local work core of its computer now (IMPL-067 B5c-2).
type WorkCoreState struct {
	// Enabled is set when the owner turned Work on for this computer (breans work on): the host announces
	// workbridgev1.CapabilityWorkCoreEnabled.
	Enabled bool
	// Live is set only while the supervised work core passed its check against the signed release, runs and answers on its
	// socket: the host announces workbridgev1.CapabilityWorkCore. A core that stopped, failed the check or stopped
	// answering is not live; the announcement is taken back by the next registration.
	Live bool
	// Files is set while the core that is live names work_files_v1 among its features: it takes the files of a message and keeps their
	// state in its journal. The host announces workfilesv1.CapabilityWorkFilesV1 only with it (IMPL-071 P7, stage 4).
	Files bool
	// Reply is set while the core that is live names work_reply_v1 among its features: it takes the reply block of a message. The host
	// announces workbridgev1.CapabilityWorkReplyV1 only with it (IMPL-071 P8).
	Reply bool
	// DueDuty is set while the verified live core reports support for scheduled duties.
	DueDuty bool
	// NativeDutyFence is set only when the verified Work core checks native grant deadlines during application.
	NativeDutyFence bool
	// NativeCoordination requires a live Work core that validates native delegations.
	NativeCoordination bool
	// SourceSheet is set while the verified Work core can record form-answer provenance.
	SourceSheet bool
	// ImageOutput is set while the live core names work_role_image_output_v1: it returns typed role-tool images over the private
	// local callback; the selected executor must also announce per-job MCP.
	ImageOutput bool
	// ImageGeneration is set while the verified Work core supports its configured image provider.
	ImageGeneration bool
	// NativeImageGeneration enables the Work core's reserved, host-executed image tool callback.
	NativeImageGeneration bool
	// ToolTurnDir is set while the live core names workskillv1.FeatureToolTurnDirV1: it takes the area of the turn with a call of
	// work_tool. The host sends the area only then; an older core decodes a call strictly and would refuse the field (D-179 item 3).
	ToolTurnDir bool
	// CanEnable is set on a computer whose program can turn Work on by its owner's command from the site and start itself again
	// (IMPL-119, D-221 item 6), whether or not Work is on now.
	CanEnable bool
	// Enabling is set while the choice from the site is recorded and the program waits for a safe moment to start again with it.
	Enabling bool
}

// defaultWorkCoreWatch is how often the host compares the state of the work core with what the Orchestrator was told.
const defaultWorkCoreWatch = 5 * time.Second

// workCoreState returns the current state of the work core; a host without Work turned on has none.
func (w *Worker) workCoreState() WorkCoreState {
	if w.cfg.WorkCore == nil {
		return WorkCoreState{}
	}
	st := w.cfg.WorkCore()
	// A core cannot run for a computer the owner did not turn Work on for: the state is judged as a whole.
	st.Live = st.Live && st.Enabled
	return st
}

// withWorkCore returns features without the work core markers and the cooperation marker and with those the work core state
// earns now. The state is read at each call, so an inventory built a moment later is true to the core of that moment. The
// cooperation protocol is announced while the host is ready for it (Config.WorkCoop); when this worker supervises a work core
// (the owner's computer after `breans work on`), only while that core is verified and live, so the announcement goes
// with work_core_v1 (R-008). A worker that supervises no core (a stand that runs it apart) announces as it always did.
func (w *Worker) withWorkCore(features []string) []string {
	out := make([]string, 0, len(features)+4)
	for _, f := range features {
		if f != workbridgev1.CapabilityWorkCore && f != workbridgev1.CapabilityWorkCoreEnabled && f != workbridgev1.CapabilityWorkCoop &&
			f != workbridgev1.CapabilityWorkFolderStackV1 && f != workbridgev1.CapabilityWorkProjectBriefV1 && f != workbridgev1.CapabilityWorkFolderUIV1 && f != workbridgev1.CapabilityWorkFolderDialogV1 && f != workbridgev1.CapabilityWorkRoleToolsV1 &&
			f != workbridgev1.CapabilityWorkRoleToolConsentV1 && f != workbridgev1.CapabilityWorkRoleImageOutputV1 && f != workbridgev1.CapabilityWorkImageGenerationV1 &&
			f != workbridgev1.CapabilityWorkStagesV2 && f != workbridgev1.CapabilityWorkBoxV1 && f != workfilesv1.CapabilityWorkFilesV1 && f != workbridgev1.CapabilityWorkVoiceV1 &&
			f != workbridgev1.CapabilityWorkShellV1 && f != workbridgev1.CapabilityWorkReplyV1 && f != workbridgev1.CapabilityWorkNoteV1 && f != workbridgev1.CapabilityWorkResourcesV1 &&
			f != workbridgev1.CapabilityWorkDecisionsV1 && f != workbridgev1.CapabilityWorkHandoffV1 && f != workbridgev1.CapabilityWorkEngineerV1 && f != workbridgev1.CapabilityWorkTaskSessionV1 &&
			f != workbridgev1.CapabilityWorkSessionSettingsV1 && f != workbridgev1.CapabilityWorkStopV1 && f != workbridgev1.CapabilityWorkRetryV1 &&
			f != workbridgev1.CapabilityWorkProjectFolderV1 && f != workbridgev1.CapabilityWorkProjectMemoryV1 && f != workbridgev1.CapabilityWorkResultV1 && f != workbridgev1.CapabilityWorkComputerAnswerV1 &&
			f != workbridgev1.CapabilityWorkDueDutyV1 && f != workbridgev1.CapabilityWorkNativeDutyFenceV1 && f != workbridgev1.CapabilityWorkNativeCoordinationV1 &&
			f != workbridgev1.CapabilityWorkSourceSheetV1 && f != workbridgev1.CapabilityWorkResumeOnlyV1 &&
			f != orch.CapabilityWorkEnableV1 && f != orch.CapabilityWorkEnablingV1 {
			out = append(out, f)
		}
	}
	st := w.workCoreState() // a host without Work turned on has none
	if st.Live {
		out = append(out, workbridgev1.CapabilityWorkCore)
		// The folder exchange (IMPL-070, D-127) is served by the live work core, which this program installs together with
		// itself, so it is announced exactly while the core is. The system dialog only where the core can open one.
		out = append(out, workbridgev1.CapabilityWorkFolderUIV1, workbridgev1.CapabilityWorkFolderStackV1, workbridgev1.CapabilityWorkProjectBriefV1)
		if runtime.GOOS == "darwin" {
			out = append(out, workbridgev1.CapabilityWorkFolderDialogV1)
		}
		out = append(out, workbridgev1.CapabilityWorkRoleToolsV1, workbridgev1.CapabilityWorkRoleToolConsentV1)
		if st.ImageOutput && slices.Contains(features, workParticipantMCPFeature) {
			out = append(out, workbridgev1.CapabilityWorkRoleImageOutputV1)
		}
		// The stages of the pool (IMPL-071, D-138): the live work core takes a task over and reads the stage marks and afterItems, so
		// the marker goes exactly while the core is live, as the tools of the roles do.
		out = append(out, workbridgev1.CapabilityWorkStagesV2)
		// The box (IMPL-071 step P4): the live work core serves a choose request that asks for one with the git program of this
		// computer, so the marker goes exactly while the core is live, as the folder exchange does. A computer without git still
		// announces it and refuses the request as box_failed.
		out = append(out, workbridgev1.CapabilityWorkBoxV1)
		// The note of a work (IMPL-071 Z7): the live work core writes it into the folder of the work, lists the notes of a folder and continues
		// one, so the marker goes exactly while the core is live, as the folder exchange does.
		out = append(out, workbridgev1.CapabilityWorkNoteV1)
		// The resource of a work (IMPL-071, D-143): the live core takes the copy away, makes it again, gates the folder and reserves it for a
		// terminal, so the marker goes exactly while the core is live, as the box does.
		out = append(out, workbridgev1.CapabilityWorkResourcesV1)
		// The journal of the decisions of a work (IMPL-071, D-147): the live core keeps it, shows it to every participant, writes it into the note and
		// carries it into a work that continues the note, so the marker goes exactly while the core is live, as the resource does.
		out = append(out, workbridgev1.CapabilityWorkDecisionsV1)
		// The handoff of a task (IMPL-072, D-148): the live core records the handoff a turn leaves and shows it to the next turn of the task, so the marker
		// goes exactly while the core is live, as the journal does.
		// The experiment B0 (IMPL-072 P9, HOST_WORK_EXPERIMENT_BASELINE=no-handoff) withholds both this marker and the session of a task.
		if !w.cfg.WithholdHandoff {
			out = append(out, workbridgev1.CapabilityWorkHandoffV1, workbridgev1.CapabilityWorkEngineerV1)
		}
		// The session of a task (IMPL-072 A1, D-148): the host keeps the session root and its passport and finds the native session it goes on in,
		// so the marker goes only while the core is live and the host can read the journals.
		if w.cfg.TaskJournals != nil && !w.cfg.WithholdHandoff {
			out = append(out, workbridgev1.CapabilityWorkTaskSessionV1)
			// A resume-only turn (D-149, a deleted agent) is refused by beginTask before the CLI is called when it cannot go on, so the marker
			// goes with the session of a task, which keeps the passport it is judged by.
			out = append(out, workbridgev1.CapabilityWorkResumeOnlyV1)
			// The memory of a task (IMPL-072, D-148): the live core of this build takes the budget of the session of a task, its warning and the
			// settings of single participants from Core, so the marker goes with the session of a task, which the settings bound.
			out = append(out, workbridgev1.CapabilityWorkSessionSettingsV1)
		}
		// The stop of a whole work (IMPL-072, P9): the live core of this build stops a work whose conversation its owner deleted, so the marker
		// goes exactly while the core is live, as the journal does.
		out = append(out, workbridgev1.CapabilityWorkStopV1)
		// The retry of a failed task (IMPL-119): the core of this release knows retry_item, and only a core of this release is live here.
		out = append(out, workbridgev1.CapabilityWorkRetryV1)
		// The answer of the computer's agent to the lead (D-241): the core of this release takes it, and its lead is offered the need task.
		out = append(out, workbridgev1.CapabilityWorkComputerAnswerV1)
		// The folder of a new project (IMPL-122, D-224): the core of this release prepares it before it builds the work.
		out = append(out, workbridgev1.CapabilityWorkProjectFolderV1, workbridgev1.CapabilityWorkProjectMemoryV1)
		// The result of a work (IMPL-122, D-224): the core of this release judges, transfers, returns, shows and opens it.
		out = append(out, workbridgev1.CapabilityWorkResultV1)
		if st.DueDuty {
			out = append(out, workbridgev1.CapabilityWorkDueDutyV1)
			if st.NativeDutyFence {
				out = append(out, workbridgev1.CapabilityWorkNativeDutyFenceV1)
			}
		}
		if st.NativeCoordination {
			out = append(out, workbridgev1.CapabilityWorkNativeCoordinationV1)
		}
		if st.SourceSheet {
			out = append(out, workbridgev1.CapabilityWorkSourceSheetV1)
		}
		// The files of a Work (IMPL-071 P7): this computer keeps their bytes in its own store and moves them to Core over the
		// stream routes, and the live core takes the files of a message into its journal, so the marker goes only while the core is live,
		// names the feature and the store is open.
		if w.cfg.WorkFiles != nil && st.Files {
			out = append(out, workfilesv1.CapabilityWorkFilesV1)
			if w.cfg.WorkFiles.transcripts != nil {
				out = append(out, workbridgev1.CapabilityWorkVoiceV1)
			}
			native := st.NativeImageGeneration && slices.Contains(features, ports.NativeImageFeature)
			if (st.ImageGeneration || native) && st.ToolTurnDir && slices.Contains(features, workParticipantMCPFeature) {
				out = append(out, workbridgev1.CapabilityWorkImageGenerationV1)
			}
		}
		// The reply block of a message (IMPL-071 P8, D-145): the live core takes it with the message and shows it to the agent, so the
		// marker goes only while the core is live and names the feature.
		if st.Reply {
			out = append(out, workbridgev1.CapabilityWorkReplyV1)
		}
	}
	// The terminal of a work (IMPL-071 Z5) is the owner's own shell: it needs tmux and the probe, no CLI, so the marker is the computer's
	// own and goes with every executor it announces, while the last probe passed.
	if w.shellEarned() {
		out = append(out, workbridgev1.CapabilityWorkShellV1)
	}
	if st.Enabled {
		out = append(out, workbridgev1.CapabilityWorkCoreEnabled)
	}
	if st.CanEnable {
		out = append(out, orch.CapabilityWorkEnableV1)
	}
	if st.Enabling && !st.Enabled {
		out = append(out, orch.CapabilityWorkEnablingV1)
	}
	if w.cfg.WorkCoop && (w.cfg.WorkCore == nil || st.Live) {
		out = append(out, workbridgev1.CapabilityWorkCoop)
	}
	return slices.Clip(out)
}

// watchWorkCore keeps the Orchestrator's inventory true to the work core: every tick it pays the announcement owed when
// the core started, stopped, failed its check or stopped answering since the last registration (reannounce sends nothing
// when nothing differs). It ends with ctx.
func (w *Worker) watchWorkCore(ctx context.Context) {
	every := w.cfg.WorkCoreWatch
	if every <= 0 {
		every = defaultWorkCoreWatch
	}
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			w.reannounce(ctx)
		}
	}
}
