package workruntime

import (
	"context"
	"strings"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/workrole"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
)

// TestFolderRequestsAnswerTheToolsOfTheRolesWithoutTheCommand (IMPL-070 B5b, D-129 items 3 and 5): a tools request is answered from
// the tool store of the computer with the role, the name, the changes-state mark, the owner's decision and the first 12 characters
// of the fingerprint; the command and the arguments are not in the answer.
func TestFolderRequestsAnswerTheToolsOfTheRolesWithoutTheCommand(t *testing.T) {
	t.Parallel()
	uc, link, _, _, _ := folderRequestsRig(t, nil, workstate.FolderRequest{ID: "t1", WorkID: "w1", Kind: workbridgev1.FolderKindTools})
	store := newMemTools()
	secret := "/Users/owner/secret/bin/deploy --token {token}"
	allowed := workrole.Tool{Name: "run_tests", Purpose: "Run the tests", WhenToUse: "after a change", Command: "go test ./...", Arguments: []workrole.ToolArgument{}}
	changing := workrole.Tool{Name: "deploy", Purpose: "Deploy", WhenToUse: "when asked", Command: secret, ChangesState: true, Arguments: []workrole.ToolArgument{}}
	store.byWork["w1"] = map[string][]workrole.Tool{"dev": {allowed, changing}}
	store.byWork["w2"] = map[string][]workrole.Tool{"qa": {allowed}}
	store.owners["w1"] = "o1"
	store.decisions["o1/"+allowed.Fingerprint()] = workstate.ToolAllowed
	uc.WithRoleTools(NewToolAdmin(store, nil))
	if out, err := uc.Execute(context.Background()); err != nil || out.Served != 1 || out.Remote != nil {
		t.Fatalf("served: %+v %v", out, err)
	}
	ans := link.answer(t, 0)
	if ans.Outcome != workstate.FolderOK || ans.Tools == nil || ans.Listing != nil || ans.Folder != nil {
		t.Fatalf("an ok tools answer: %+v", ans)
	}
	got := *ans.Tools
	if len(got) != 2 {
		t.Fatalf("only the tools of the work asked: %+v", got)
	}
	byName := map[string]workstate.FolderToolState{}
	for _, g := range got {
		byName[g.Name] = g
	}
	if g := byName["run_tests"]; g.Role != "dev" || g.State != workstate.ToolAllowed || g.ChangesState || g.Digest != allowed.Fingerprint()[:12] {
		t.Fatalf("run_tests: %+v", g)
	}
	if g := byName["deploy"]; g.State != workstate.ToolAllowed || !g.ChangesState || len(g.Digest) != 12 {
		t.Fatalf("deploy: %+v", g)
	}
	if strings.Contains(strings.Join([]string{got[0].Digest, got[1].Digest, got[0].Name, got[1].Name}, "|"), "secret") {
		t.Fatalf("the command leaked into the answer: %+v", got)
	}
}

// TestFolderRequestsAnswerAnEmptyToolListAndRefuseWithoutTheAdmin: a work with no tools is an answer with an empty list, and a
// scenario built without the tool admin refuses the request with the reason failed instead of staying silent.
func TestFolderRequestsAnswerAnEmptyToolListAndRefuseWithoutTheAdmin(t *testing.T) {
	t.Parallel()
	uc, link, _, _, _ := folderRequestsRig(t, nil,
		workstate.FolderRequest{ID: "t1", WorkID: "w9", Kind: workbridgev1.FolderKindTools})
	if _, err := uc.Execute(context.Background()); err != nil {
		t.Fatal(err)
	}
	if ans := link.answer(t, 0); ans.Outcome != workstate.FolderRefused || ans.Reason != workbridgev1.FolderReasonFailed {
		t.Fatalf("without the admin: %+v", ans)
	}
	uc2, link2, _, _, _ := folderRequestsRig(t, nil, workstate.FolderRequest{ID: "t2", WorkID: "w9", Kind: workbridgev1.FolderKindTools})
	uc2.WithRoleTools(NewToolAdmin(newMemTools(), nil))
	if _, err := uc2.Execute(context.Background()); err != nil {
		t.Fatal(err)
	}
	if ans := link2.answer(t, 0); ans.Outcome != workstate.FolderOK || ans.Tools == nil || len(*ans.Tools) != 0 {
		t.Fatalf("an empty list is an answer: %+v", ans)
	}
}
