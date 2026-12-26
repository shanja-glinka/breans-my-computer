package workruntime

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"slices"

	"github.com/shanja-glinka/agent-threads/services/main/internal/app/workids"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workskillv1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

const nativeMergeCallPrefix = "@host-merge:"

// laneBase returns the commit a writing attempt of a project starts from in the copy of its task. A task that goes on after its own attempt was cut off
// takes the files as that attempt left them (D-245); the files of any other task are no start. A task that combines two finished parts finds both
// versions in the files. The caller holds the lock of the repository.
func (uc *Workspace) laneBase(ctx context.Context, binding workskillv1.Binding, mode string, st work.State, attempt work.Attempt, parent, key string) (string, error) {
	resumed := false
	base, err := uc.projects.CleanProjectChildHead(ctx, parent, key)
	if errors.Is(err, workstate.ErrProjectBoxDirty) {
		last, found, readErr := uc.lastLaneWriter(ctx, st, attempt, key)
		if readErr != nil {
			return "", readErr
		}
		if !found || last.ItemID != attempt.ItemID || last.Outcome == work.OutcomeOpen || last.Outcome == work.OutcomeUnknownEffect {
			return "", err
		}
		resumed = true
		base, err = uc.projects.ResumableChildHead(ctx, parent, key)
	}
	if err != nil {
		return "", err
	}
	item, _ := st.Item(attempt.ItemID)
	pin := item.Merge
	if pin == nil {
		return base, nil
	}
	var merge workstate.BoxMerge
	if resumed {
		merge, err = uc.projects.ProjectMerge(ctx, parent, key, pin.OtherHead)
	} else {
		merge, err = uc.projects.MergeIntoBox(ctx, parent, key, pin.OtherHead, func(ctx context.Context) error {
			return uc.confirmProjectAttempt(ctx, binding, mode, st, attempt.ItemID)
		})
	}
	if err != nil {
		return "", err
	}
	if merge.PartHead != pin.PartHead || merge.OtherHead != pin.OtherHead {
		// The copy already holds an unfinished merge of other versions: this task was not given for them.
		return "", projectFolderError("project_merge_changed")
	}
	if resumed {
		return base, nil
	}
	return uc.projects.CleanProjectChildHead(ctx, parent, key)
}

// lastLaneWriter returns the last earlier attempt that was given the same copy to write in: what is not committed there is its work.
func (uc *Workspace) lastLaneWriter(ctx context.Context, st work.State, current work.Attempt, boxKey string) (work.Attempt, bool, error) {
	for _, att := range slices.Backward(st.Attempts) {
		if att.ExecutionRequestID == current.ExecutionRequestID {
			continue
		}
		if key, integrate := attemptProjectBox(st, att.ExecutionRequestID, att.ItemID); key == "" || integrate || projectBoxKey(st, key) != boxKey {
			continue
		}
		_, meta, err := uc.readProjectSession(ctx, workskillv1.AttemptRef{WorkID: st.Work.ID, ExecutionRequestID: att.ExecutionRequestID})
		if err != nil {
			return work.Attempt{}, false, err
		}
		if meta.Project != nil && meta.Project.Prepared != nil && meta.Project.Prepared.Mode == workbridgev1.WorkspaceWrite {
			return att, true, nil
		}
	}
	return work.Attempt{}, false, nil
}

// openMerge gives the team the task of combining two finished parts that git could not combine (D-245). The verifier waits for it and its attempt is
// not spent. A conflict no task can solve, and a refusal of the work (a third merge for one verification), leave the start refused as before.
func (uc *Workspace) openMerge(ctx context.Context, binding workskillv1.Binding, before work.State, itemID string, cause error) {
	conflict, ok := errors.AsType[*workstate.ProjectBoxConflict](cause)
	if !ok || len(conflict.Files) == 0 || before.Resource == nil {
		return
	}
	request := lifecycleRequestID(nativeMergeCallPrefix, binding)
	in := work.OpenMergeInput{
		CommandRef: skillCommandRef(request, binding.Ref.ExecutionRequestID), Origin: reportOrigin, ExecutionRequestID: binding.Ref.ExecutionRequestID,
		MergeItemID: workids.Derived("merge-", binding.Ref.ExecutionRequestID), PartHead: conflict.PartHead, OtherHead: conflict.OtherHead,
		Files: conflict.Files, ResourceGeneration: before.Resource.Generation,
	}
	fp, err := skillFingerprint(binding, request, "project_merge_opened", mustJSON(in))
	if err == nil {
		_, _, _, err = uc.attempts.ApplySkillCall(ctx, binding.Ref.WorkID, binding.Ref.ExecutionRequestID, request, fp,
			func(st work.State, session workstate.SkillSession) (work.State, []work.Event, []work.Outgoing, workstate.SkillSession, json.RawMessage, error) {
				meta, err := decodeSkillMetadata(session.Data)
				if err != nil {
					return st, nil, nil, session, nil, err
				}
				attempt, _, err := validateNativeAttempt(st, binding, false)
				if err != nil || !meta.Native || meta.Closed || meta.Binding != binding || attempt.ItemID != itemID || !meta.matchesProject(st, itemID) {
					return st, nil, nil, session, nil, projectFolderError("project_attempt_unavailable")
				}
				next, evs, outs, err := st.OpenMerge(in)
				if err != nil {
					return st, nil, nil, session, nil, err
				}
				next, more := next.Settle(st, evs, work.SettleInput{CommandRef: in.CommandRef, Origin: reportOrigin, NowMs: nowMs(uc.resources.clock)})
				return next, append(evs, more...), outs, session, json.RawMessage(`{"merge":"opened"}`), nil
			})
	}
	if err != nil && ctx.Err() == nil {
		uc.resources.log.WarnContext(ctx, "the task that combines two parts of a project was not opened", slog.String("work", binding.Ref.WorkID), slog.String("error", err.Error()))
	}
}

// mergeCheck reads for a hand-in what is left to decide in the task that combines two parts; nil for any other task.
func (uc *Workspace) mergeCheck(ctx context.Context, ref workskillv1.AttemptRef) *work.ProjectMergeCheck {
	if uc == nil || uc.attempts == nil || uc.projects == nil || uc.resources == nil {
		return nil
	}
	st, meta, err := uc.readProjectSession(ctx, ref)
	if err != nil {
		return nil
	}
	unlock := uc.resources.lock(repoOf(st))
	defer unlock()
	return uc.laneMerge(ctx, st, meta)
}

// laneMerge is mergeCheck for a caller that holds the lock of the repository.
func (uc *Workspace) laneMerge(ctx context.Context, st work.State, meta skillMetadata) *work.ProjectMergeCheck {
	att, ok := attemptOf(st, meta.Binding.Ref.ExecutionRequestID)
	if !ok || st.Resource == nil || meta.Project == nil || meta.Project.Prepared == nil {
		return nil
	}
	item, _ := st.Item(att.ItemID)
	if item.Merge == nil {
		return nil
	}
	merge, err := uc.projects.ProjectMerge(ctx, st.Resource.Facts.Path, meta.Project.Prepared.Box, item.Merge.OtherHead)
	if err != nil {
		return nil // without the look at the files the work refuses the hand-in
	}
	return &work.ProjectMergeCheck{PartHead: merge.PartHead, OtherHead: merge.OtherHead, Unresolved: merge.Unresolved}
}
