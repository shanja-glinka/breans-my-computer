package workruntime

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"slices"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

func (meta skillMetadata) needsProjectSnapshot(action workbridgev1.Action) bool {
	return meta.Project != nil && !meta.Project.Integrate && meta.Project.Prepared != nil && meta.Project.Prepared.Base != "" &&
		projectResultSubmit(action)
}

func projectResultSubmit(action workbridgev1.Action) bool {
	return action.Action == workbridgev1.ActionSubmit && (len(action.Evidence) == 0 || action.Evidence[0] != "blocked")
}

// snapshotProjectResult runs only for a trusted successful terminal report. A current, prepared native submission
// proves the role, its scope and the clean checkout from which it started. The journal applies that submission only
// once its scoped changes have been recorded in the child's branch.
func (uc *Workspace) snapshotProjectResult(ctx context.Context, before work.State, original skillMetadata, current func() bool, at int64) acceptTree {
	if uc == nil || uc.attempts == nil || uc.resources == nil || uc.projects == nil || before.Resource == nil {
		return acceptTree{snapshotFailure: "project_workspace_unavailable"}
	}
	unlock := uc.resources.lock(repoOf(before))
	defer unlock()
	check := uc.laneMerge(ctx, before, original)
	admit := func(ctx context.Context) error {
		return uc.admitProjectSnapshot(ctx, before, original, current, at, check)
	}
	if err := admit(ctx); err != nil {
		return snapshotFailure(err)
	}
	pin := *original.Project.Prepared
	input := workstate.ProjectSnapshot{
		Parent: before.Resource.Facts.Path, Box: pin.Box, Base: pin.Base, Paths: pin.Paths,
		Attempt: fmt.Sprintf("%x", sha256.Sum256(fmt.Appendf(nil, "%q %q", before.Work.ID, original.Binding.Ref.ExecutionRequestID))),
	}
	if err := uc.projects.SnapshotProjectBox(ctx, input, admit); err != nil {
		return snapshotFailure(projectDiskError(err))
	}
	return acceptTree{snapshot: true, mergeCheck: check}
}

func (uc *Workspace) admitProjectSnapshot(ctx context.Context, before work.State, original skillMetadata, current func() bool, at int64, check *work.ProjectMergeCheck) error {
	if ctx.Err() != nil || current != nil && !current() {
		return projectFolderError("project_attempt_unavailable")
	}
	binding := original.Binding
	st, session, err := uc.attempts.ReadSkillSession(ctx, binding.Ref.WorkID, binding.Ref.ExecutionRequestID)
	if err != nil {
		return err
	}
	meta, err := decodeSkillMetadata(session.Data)
	if err != nil {
		return err
	}
	attempt, actor, err := validateNativeAttempt(st, binding, false)
	if err != nil || st.Stopped() || !meta.Native || meta.Binding != binding || meta.Pending == nil || meta.Pending.Binding != binding ||
		meta.Pending.RequestID != original.Pending.RequestID || !meta.matchesProject(st, attempt.ItemID) || !actionTargetsEqual(st, *meta.Pending) ||
		!meta.needsProjectSnapshot(meta.Pending.Action) || grantedWorkspace(st, attempt) != workbridgev1.WorkspaceWrite {
		return projectFolderError("project_attempt_unavailable")
	}
	pin := meta.Project.Prepared
	key, _ := st.ProjectBox(attempt.ItemID)
	if st.Resource == nil || pin.Generation != st.Resource.Generation || pin.Box != projectBoxKey(st, key) ||
		pin.Mode != workbridgev1.WorkspaceWrite || !slices.Equal(pin.Paths, st.ProjectBuildFiles(attempt.ItemID)) {
		return projectFolderError("project_workspace_unavailable")
	}
	if _, err := uc.projectRoot(ctx, st, before.Resource.Facts); err != nil {
		return err
	}
	coverage := skillAcceptanceCoverage(session, st, actor, attempt.ExecutionRequestID)
	coverage.MergeCheck = check
	ref := skillCommandRef(meta.Pending.RequestID, attempt.ExecutionRequestID)
	if _, _, _, err := applyActionWithCoverage(st, ref, attempt.ExecutionRequestID, meta.Pending.Action, at, coverage); err != nil {
		return projectFolderError("project_submission_unavailable")
	}
	return nil
}

func snapshotFailure(err error) acceptTree {
	if folderErr, ok := errors.AsType[*FolderError](err); ok {
		return acceptTree{snapshotFailure: folderErr.Reason}
	}
	return acceptTree{snapshotFailure: "project_snapshot_unavailable"}
}
