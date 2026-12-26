package workruntime

import (
	"slices"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
)

func TestPreparedFolderReportsTheStackOfTheBoundCopy(t *testing.T) {
	t.Parallel()
	workID := "work"
	repo := t.TempDir()
	plan := PlanBox(repo, workID)
	link := newFolderLink()
	folders := docFolders{path: plan.Path, mode: workbridgev1.WorkspaceWrite, found: true}
	var reads []string
	uc := NewProjectFolders(nil, folders, nil, FolderPolicy{}, nil, link, nil).
		WithStack(func(path string) *workbridgev1.FolderStack {
			reads = append(reads, path)
			return &workbridgev1.FolderStack{Names: []string{"django"}}
		})
	for _, wantStack := range []bool{false, true} {
		if err := uc.Prepare(t.Context(), workID, workbridgev1.WorkspaceWrite, workbridgev1.ProjectFolder{}, wantStack); err != nil {
			t.Fatal(err)
		}
	}
	before, after := link.answer(t, 0), link.answer(t, 1)
	if before.Folder == nil || before.Folder.Stack != nil ||
		after.Folder == nil || after.Folder.Stack == nil || !slices.Equal(after.Folder.Stack.Names, []string{"django"}) ||
		after.Folder.BoxBranch != plan.Branch || after.ID != workbridgev1.CreationFolderAnswerID(workID) {
		t.Fatalf("prepared answers: %+v, %+v", before.Folder, after.Folder)
	}
	if !slices.Equal(reads, []string{plan.Path}) {
		t.Fatalf("stack read from %q, want %q", reads, plan.Path)
	}
}
