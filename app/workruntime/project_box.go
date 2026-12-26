package workruntime

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workskillv1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

type projectAttemptStore interface {
	workstate.SkillSessionReader
	workstate.SkillStore
}

// WithProjectBoxes lets the workspace scenario resolve an authorized attempt to a registered Git worktree. The same
// BoxResources scenario serializes allocation and composition with release and owner shell reservations.
func (uc *Workspace) WithProjectBoxes(attempts projectAttemptStore, resources *BoxResources, disk workstate.ProjectBoxDisk) *Workspace {
	uc.attempts, uc.resources, uc.projects = attempts, resources, disk
	return uc
}

// projectFolder returns the current project attempt's directory. Only the start of a host turn can allocate a child
// or compose it into the Work box. Tools and checks may use the established directory while the same binding is live.
func (uc *Workspace) projectFolder(ctx context.Context, binding workskillv1.Binding, mode string, start bool) (WorkspaceResult, error) {
	if uc == nil || uc.attempts == nil || uc.resources == nil || uc.projects == nil {
		return WorkspaceResult{}, projectFolderError("project_workspace_unavailable")
	}
	workID := binding.Ref.WorkID
	initial, err := uc.resources.state(ctx, workID)
	if err != nil {
		return WorkspaceResult{}, err
	}
	if initial.Resource == nil {
		return WorkspaceResult{}, projectFolderError("project_requires_work_box")
	}
	unlock := uc.resources.lock(repoOf(initial))
	defer unlock()
	st, attempt, scope, err := uc.projectAttempt(ctx, binding, mode)
	if err != nil {
		return WorkspaceResult{}, err
	}
	key, integrate := st.ProjectBox(attempt.ItemID)
	if key == "" {
		return WorkspaceResult{}, projectFolderError("project_attempt_unavailable")
	}
	root, err := uc.projectRoot(ctx, st, initial.Resource.Facts)
	if err != nil {
		return WorkspaceResult{}, err
	}
	key = projectBoxKey(st, key)
	prepared := scope.Prepared
	if prepared != nil {
		if prepared.Box != key || prepared.Generation != st.Resource.Generation || start && prepared.Mode != mode {
			return WorkspaceResult{}, projectFolderError("project_attempt_unavailable")
		}
		if prepared.Mode == workbridgev1.WorkspaceRead {
			mode = workbridgev1.WorkspaceRead
		}
	} else if !start {
		return WorkspaceResult{}, projectFolderError("project_attempt_unavailable")
	}
	if integrate {
		if mode != workbridgev1.WorkspaceRead {
			return WorkspaceResult{}, projectFolderError("project_workspace_mode_refused")
		}
		if prepared == nil && st.ProjectComposes(attempt.ItemID) {
			if reason, err := uc.resources.shellWord(ctx, workID); err != nil || reason != "" {
				return WorkspaceResult{}, projectFolderError("project_work_box_in_use")
			}
			if err := uc.projects.ComposeProjectBox(ctx, root.RealPath, key, func(ctx context.Context) error {
				return uc.confirmProjectAttempt(ctx, binding, mode, st, attempt.ItemID)
			}); err != nil {
				uc.openMerge(ctx, binding, st, attempt.ItemID, err)
				return WorkspaceResult{}, projectDiskError(err)
			}
		}
		version, err := uc.readProjectVersion(ctx, root.RealPath, projectWorkspaceVersion{Box: key, Mode: mode, Generation: st.Resource.Generation})
		if err != nil {
			return WorkspaceResult{}, err
		}
		if pin, ok := st.ProjectFollowupCheckout(attempt.ItemID); ok && !pin.Matches(version.Commit+":"+version.Digest, version.Generation) {
			return WorkspaceResult{}, projectFolderError("project_delivery_followup_checkout_changed")
		}
		if prepared != nil && (prepared.Commit != version.Commit || prepared.Digest != version.Digest) {
			return WorkspaceResult{}, projectFolderError("project_verification_tree_changed")
		}
		if prepared == nil {
			if err := uc.rememberProjectVersion(ctx, binding, st, version); err != nil {
				return WorkspaceResult{}, err
			}
		}
		root.Mode = mode
		return root, nil
	}
	files := st.ProjectBuildFiles(attempt.ItemID)
	if mode == workbridgev1.WorkspaceWrite && attempt.Snapshot.Development && len(files) == 0 {
		return WorkspaceResult{}, projectFolderError("project_plan_scope_unavailable")
	}
	path, err := uc.projects.ProjectBox(ctx, root.RealPath, key, prepared == nil)
	if err != nil {
		return WorkspaceResult{}, projectDiskError(err)
	}
	if err := uc.confirmProjectAttempt(ctx, binding, mode, st, attempt.ItemID); err != nil {
		return WorkspaceResult{}, err
	}
	checked, err := uc.check(ctx, workID, path, mode)
	if err != nil {
		return WorkspaceResult{}, err
	}
	if prepared == nil {
		version := projectWorkspaceVersion{Box: key, Mode: mode, Generation: st.Resource.Generation}
		if mode == workbridgev1.WorkspaceWrite && len(files) > 0 {
			version.Base, err = uc.laneBase(ctx, binding, mode, st, attempt, root.RealPath, key)
			if err != nil {
				return WorkspaceResult{}, projectDiskError(err)
			}
			version.Paths = slices.Clone(files)
		}
		if err := uc.rememberProjectVersion(ctx, binding, st, version); err != nil {
			return WorkspaceResult{}, err
		}
	}
	return checked, nil
}

func projectBoxKey(st work.State, key string) string {
	return fmt.Sprintf("%x", sha256.Sum256(fmt.Appendf(nil, "%q %q %q %q", st.Work.ID, st.Resource.Facts.Path, st.Resource.Facts.Branch, key)))
}

// projectCheckFolder opens no box and exists for computer-owned batch checks and acceptance rereads rather than CLI turns.
func (uc *Workspace) projectCheckFolder(ctx context.Context, st work.State, itemID string) (string, error) {
	if uc == nil || uc.resources == nil || uc.projects == nil || st.Resource == nil {
		return "", projectFolderError("project_requires_work_box")
	}
	key, integrate := st.ProjectBox(itemID)
	unlock := uc.resources.lock(repoOf(st))
	defer unlock()
	current, err := uc.resources.state(ctx, st.Work.ID)
	if err != nil {
		return "", err
	}
	if now, nowIntegrates := current.ProjectBox(itemID); current.Stopped() || key == "" || now != key || nowIntegrates != integrate {
		return "", projectFolderError("project_attempt_unavailable")
	}
	root, err := uc.projectRoot(ctx, current, st.Resource.Facts)
	if err != nil || integrate {
		return root.RealPath, err
	}
	path, err := uc.projects.ProjectBox(ctx, root.RealPath, projectBoxKey(current, key), false)
	if err != nil {
		return "", projectDiskError(err)
	}
	checked, err := uc.check(ctx, current.Work.ID, path, workbridgev1.WorkspaceRead)
	return checked.RealPath, err
}

func (uc *Workspace) projectAttempt(ctx context.Context, binding workskillv1.Binding, mode string) (work.State, work.Attempt, *skillProjectWorkspace, error) {
	if err := ctx.Err(); err != nil {
		return work.State{}, work.Attempt{}, nil, err
	}
	st, session, err := uc.attempts.ReadSkillSession(ctx, binding.Ref.WorkID, binding.Ref.ExecutionRequestID)
	if err != nil {
		return work.State{}, work.Attempt{}, nil, err
	}
	meta, err := decodeSkillMetadata(session.Data)
	if err != nil {
		return work.State{}, work.Attempt{}, nil, err
	}
	if !meta.Native || meta.Closed || meta.Binding != binding || st.Stopped() {
		return work.State{}, work.Attempt{}, nil, projectFolderError("project_attempt_unavailable")
	}
	attempt, _, err := validateNativeAttempt(st, binding, false)
	if err != nil || meta.Project == nil || !meta.matchesProject(st, attempt.ItemID) {
		return work.State{}, work.Attempt{}, nil, projectFolderError("project_attempt_unavailable")
	}
	grant := grantedWorkspace(st, attempt)
	mayRead := mode == workbridgev1.WorkspaceRead && (grant == workbridgev1.WorkspaceRead || grant == workbridgev1.WorkspaceWrite)
	mayWrite := mode == workbridgev1.WorkspaceWrite && grant == workbridgev1.WorkspaceWrite
	if !mayRead && !mayWrite {
		return work.State{}, work.Attempt{}, nil, projectFolderError("project_workspace_mode_refused")
	}
	return st, attempt, meta.Project, nil
}

func (uc *Workspace) projectRoot(ctx context.Context, st work.State, original work.BoxFacts) (WorkspaceResult, error) {
	r := st.Resource
	if r == nil || r.State != work.ResourceActive || r.Blocked != "" || r.Facts != original ||
		!r.AdmitsFolder() || !isProjectWorkBox(r.Facts) {
		return WorkspaceResult{}, projectFolderError("project_requires_work_box")
	}
	path, mode, found, err := uc.folders.Folder(ctx, st.Work.ID)
	if err != nil {
		return WorkspaceResult{}, err
	}
	if !found || mode != workbridgev1.WorkspaceWrite || path != r.Facts.Path {
		return WorkspaceResult{}, projectFolderError("project_requires_work_box")
	}
	root, err := uc.check(ctx, st.Work.ID, path, mode)
	if err != nil {
		return WorkspaceResult{}, err
	}
	if _, reason := uc.resources.verify(ctx, r.Facts); reason != "" || root.RealPath != r.Facts.Path {
		return WorkspaceResult{}, projectFolderError("project_requires_work_box")
	}
	return root, nil
}

func (uc *Workspace) confirmProjectAttempt(ctx context.Context, binding workskillv1.Binding, mode string, before work.State, itemID string) error {
	now, attempt, _, err := uc.projectAttempt(ctx, binding, mode)
	if err != nil {
		return err
	}
	key, integrate := before.ProjectBox(itemID)
	if current, isIntegration := now.ProjectBox(attempt.ItemID); current != key || isIntegration != integrate || now.Resource == nil ||
		now.Resource.Generation != before.Resource.Generation {
		return projectFolderError("project_attempt_unavailable")
	}
	_, err = uc.projectRoot(ctx, now, before.Resource.Facts)
	return err
}

func (uc *Workspace) rememberProjectVersion(ctx context.Context, binding workskillv1.Binding, before work.State, version projectWorkspaceVersion) error {
	request := lifecycleRequestID(nativeProjectCallPrefix, binding)
	fp, err := skillFingerprint(binding, request, "project_workspace_prepared", mustJSON(version))
	if err != nil {
		return err
	}
	_, _, _, err = uc.attempts.ApplySkillCall(ctx, binding.Ref.WorkID, binding.Ref.ExecutionRequestID, request, fp,
		func(st work.State, session workstate.SkillSession) (work.State, []work.Event, []work.Outgoing, workstate.SkillSession, json.RawMessage, error) {
			meta, err := decodeSkillMetadata(session.Data)
			if err != nil {
				return st, nil, nil, session, nil, err
			}
			attempt, _, err := validateNativeAttempt(st, binding, false)
			if err != nil || !meta.Native || meta.Closed || meta.Binding != binding || st.Stopped() || meta.Project == nil || !meta.matchesProject(st, attempt.ItemID) ||
				st.Resource == nil || st.Resource.Generation != version.Generation || st.Resource.Facts != before.Resource.Facts {
				return st, nil, nil, session, nil, projectFolderError("project_attempt_unavailable")
			}
			meta.Project.Prepared = &version
			session.Data, err = encodeSkillMetadata(meta)
			return st, nil, nil, session, json.RawMessage(`{"prepared":true}`), err
		})
	if errors.Is(err, workstate.ErrFingerprintMismatch) {
		return projectFolderError("project_verification_tree_changed")
	}
	return err
}

func (uc *Workspace) readProjectVersion(ctx context.Context, dir string, version projectWorkspaceVersion) (projectWorkspaceVersion, error) {
	commit, err := uc.projects.CleanProjectHead(ctx, dir)
	if err != nil {
		return projectWorkspaceVersion{}, projectDiskError(err)
	}
	digest, err := uc.projects.TreeDigest(ctx, dir)
	if err != nil || digest == "" {
		return projectWorkspaceVersion{}, projectFolderError("project_verification_tree_changed")
	}
	if end, err := uc.projects.CleanProjectHead(ctx, dir); err != nil || end != commit {
		return projectWorkspaceVersion{}, projectFolderError("project_verification_tree_changed")
	}
	version.Commit, version.Digest = commit, digest
	return version, nil
}

func (meta skillMetadata) provesProjectTree(tree acceptTree) bool {
	if meta.Project == nil || !meta.Project.Integrate {
		return true
	}
	pin := meta.Project.Prepared
	return pin != nil && pin.Commit != "" && tree.fixed && tree.commit == pin.Commit && tree.digest == pin.Digest
}

func projectTreeRefusal(response workskillv1.Response) workskillv1.Response {
	return responseRefusal(response, "project_verification_tree_changed", "the Work checkout no longer matches the version prepared for this verification", "action", "", nil)
}

// projectVerifierVersion gives a computer-owned check the clean commit and digest pinned for this live verifier.
// The zero version is returned for ordinary attempts that do not need a project verification version.
func (uc *Workspace) projectVerifierVersion(ctx context.Context, binding workskillv1.Binding) (projectWorkspaceVersion, error) {
	if uc == nil || uc.attempts == nil {
		return projectWorkspaceVersion{}, nil
	}
	st, meta, err := uc.readProjectSession(ctx, binding.Ref)
	if err != nil || meta.Project == nil || !meta.Project.Integrate {
		return projectWorkspaceVersion{}, err
	}
	attempt, _, err := validateNativeAttempt(st, binding, false)
	if err != nil || meta.Binding != binding || meta.Closed || !meta.Native {
		return projectWorkspaceVersion{}, projectFolderError("project_attempt_unavailable")
	}
	return uc.projectVersionForAttempt(ctx, st, attempt.ItemID, meta)
}

// projectReportTree also works after the host has closed its callback and the terminal result is in transit.
func (uc *Workspace) projectReportTree(ctx context.Context, ref workskillv1.AttemptRef) acceptTree {
	if uc == nil || uc.attempts == nil {
		return acceptTree{}
	}
	st, meta, err := uc.readProjectSession(ctx, ref)
	if err != nil {
		return acceptTree{}
	}
	return uc.projectTreeForSession(ctx, st, meta, ref.ExecutionRequestID)
}

func (uc *Workspace) projectTreeForSession(ctx context.Context, st work.State, meta skillMetadata, executionID string) acceptTree {
	if uc == nil || !meta.Native || st.Project == nil || !st.Project.Boxes {
		return acceptTree{}
	}
	for _, attempt := range st.Attempts {
		if attempt.ExecutionRequestID == executionID && attempt.Outcome == work.OutcomeOpen {
			if proof, verifier := st.ProjectReportProof(attempt.ItemID); proof != "" {
				version := uc.projectAcceptanceVersion(ctx, st, verifier)
				check := &work.ProjectVersionCheck{ProofID: proof}
				if version.Commit != "" && version.Digest != "" {
					check.Current = true
					check.Revision = version.Commit + ":" + version.Digest
				}
				return acceptTree{projectVersion: check}
			}
			if meta.Project == nil || !meta.Project.Integrate {
				return acceptTree{}
			}
			version, err := uc.projectVersionForAttempt(ctx, st, attempt.ItemID, meta)
			return acceptTree{commit: version.Commit, digest: version.Digest, fixed: err == nil}
		}
	}
	return acceptTree{}
}

func (uc *Workspace) projectAcceptanceTree(ctx context.Context, st work.State, itemID string) string {
	return uc.projectAcceptanceVersion(ctx, st, itemID).Digest
}

// projectWatchedVersion reads the integrated Work box without allocating a lane
// or using an archived verifier's attempt grant.
func (uc *Workspace) projectWatchedVersion(ctx context.Context, st work.State, basis work.ProjectDeliveryBasis) projectWorkspaceVersion {
	if uc.resources == nil || uc.projects == nil {
		return projectWorkspaceVersion{}
	}
	unlock := uc.resources.lock(repoOf(st))
	defer unlock()
	current, err := uc.resources.state(ctx, st.Work.ID)
	if err != nil {
		return projectWorkspaceVersion{}
	}
	if now, ok := current.ProjectDeliveryBasis(); !ok || now != basis {
		return projectWorkspaceVersion{}
	}
	root, err := uc.projectRoot(ctx, current, st.Resource.Facts)
	if err != nil {
		return projectWorkspaceVersion{}
	}
	version, _ := uc.readProjectVersion(ctx, root.RealPath, projectWorkspaceVersion{})
	return version
}

func (uc *Workspace) projectAcceptanceVersion(ctx context.Context, st work.State, itemID string) projectWorkspaceVersion {
	if uc == nil || uc.attempts == nil {
		return projectWorkspaceVersion{}
	}
	for _, item := range st.Items {
		if item.ID != itemID || (item.State != work.ItemSubmitted && item.State != work.ItemDone) {
			continue
		}
		for _, attempt := range st.Attempts {
			if attempt.ItemID != itemID || attempt.Generation != item.Generation || attempt.Outcome != work.OutcomeSubmitted || attempt.Result == nil {
				continue
			}
			ref := workskillv1.AttemptRef{WorkID: st.Work.ID, ExecutionRequestID: attempt.ExecutionRequestID}
			current, meta, err := uc.readProjectSession(ctx, ref)
			if err != nil || !meta.Native {
				return projectWorkspaceVersion{}
			}
			version, err := uc.projectVersionForAttempt(ctx, current, itemID, meta)
			if err == nil {
				return version
			}
			return projectWorkspaceVersion{}
		}
	}
	return projectWorkspaceVersion{}
}

func (uc *Workspace) readProjectSession(ctx context.Context, ref workskillv1.AttemptRef) (work.State, skillMetadata, error) {
	st, session, err := uc.attempts.ReadSkillSession(ctx, ref.WorkID, ref.ExecutionRequestID)
	if err != nil {
		return work.State{}, skillMetadata{}, err
	}
	meta, err := decodeSkillMetadata(session.Data)
	return st, meta, err
}

func (uc *Workspace) projectVersionForAttempt(ctx context.Context, st work.State, itemID string, meta skillMetadata) (projectWorkspaceVersion, error) {
	key, integrate := st.ProjectBox(itemID)
	if !integrate || !meta.matchesProject(st, itemID) || meta.Project.Prepared == nil || st.Resource == nil {
		return projectWorkspaceVersion{}, projectFolderError("project_attempt_unavailable")
	}
	pin := *meta.Project.Prepared
	if pin.Box != projectBoxKey(st, key) || pin.Generation != st.Resource.Generation {
		return projectWorkspaceVersion{}, projectFolderError("project_attempt_unavailable")
	}
	dir, err := uc.projectCheckFolder(ctx, st, itemID)
	if err != nil {
		return projectWorkspaceVersion{}, err
	}
	version, err := uc.readProjectVersion(ctx, dir, pin)
	if err != nil {
		return projectWorkspaceVersion{}, err
	}
	if followup, ok := st.ProjectFollowupCheckout(itemID); ok && !followup.Matches(version.Commit+":"+version.Digest, version.Generation) {
		return projectWorkspaceVersion{}, projectFolderError("project_delivery_followup_checkout_changed")
	}
	if !meta.provesProjectTree(acceptTree{commit: version.Commit, digest: version.Digest, fixed: true}) {
		return projectWorkspaceVersion{}, projectFolderError("project_verification_tree_changed")
	}
	return version, nil
}

func projectFolderError(reason string) error { return &FolderError{Reason: reason} }

func isProjectWorkBox(f work.BoxFacts) bool {
	return filepath.Base(filepath.Dir(f.Path)) == BoxDirName && strings.HasPrefix(f.Branch, BoxBranchPrefix) && f.GitDir != "" && f.RepoIno != 0
}

func projectDiskError(err error) error {
	switch {
	case errors.Is(err, workstate.ErrProjectBoxDirty):
		return projectFolderError("project_box_dirty")
	case errors.Is(err, workstate.ErrProjectBoxConflict):
		return projectFolderError("project_box_conflict")
	case errors.Is(err, workstate.ErrProjectMergeLeft):
		return projectFolderError("project_merge_markers_left")
	case errors.Is(err, workstate.ErrProjectSnapshotScope):
		return projectFolderError("project_snapshot_outside_approved_paths")
	default:
		if folderErr, ok := errors.AsType[*FolderError](err); ok {
			return folderErr
		}
		return projectFolderError("project_box_unavailable")
	}
}
