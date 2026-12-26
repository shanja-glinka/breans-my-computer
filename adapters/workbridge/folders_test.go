package workbridge

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/platform/machinehttp"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
)

func foldersAnswer(requests ...workbridgev1.FolderRequest) func(w http.ResponseWriter, c call) {
	return func(w http.ResponseWriter, _ call) {
		machinehttp.WriteJSON(w, http.StatusOK, workbridgev1.FolderPollResponse{Header: wire.V1(), Requests: requests, Active: true})
	}
}

// TestPollFoldersCarriesTheRequestsAndTheActiveFlag: the requests Core hands out and its active flag reach the caller, and the
// call goes to the folders route of this host under the host route class.
func TestPollFoldersCarriesTheRequestsAndTheActiveFlag(t *testing.T) {
	srv, fc := newFakeCore(t, foldersAnswer(
		workbridgev1.FolderRequest{ID: "f1", WorkID: "w", Kind: "list", Input: "~/p", WantStack: true},
		workbridgev1.FolderRequest{ID: "f2", WorkID: "w", Kind: "choose", Path: "/home/a/p", Mode: "read"},
	))
	got, err := newBridge(t, srv, fixedStates{}).PollFolders(context.Background(), 4)
	if err != nil || !got.Active || len(got.Requests) != 2 || got.Requests[0].Input != "~/p" || !got.Requests[0].WantStack || got.Requests[1].WantStack || got.Requests[1].Path != "/home/a/p" || got.Requests[1].Mode != "read" {
		t.Fatalf("poll: %+v, %v", got, err)
	}
	if len(fc.calls) != 1 || fc.calls[0].method != http.MethodPost || !strings.HasSuffix(fc.calls[0].path, "/hosts/"+testHost+"/work:folders") || fc.calls[0].body["limit"] != float64(4) {
		t.Fatalf("calls: %+v", fc.calls)
	}
}

// TestPollFoldersRefusesWhatTheContractRefuses: a limit outside the bound is refused before any call, and a malformed or
// excessive answer of Core is a failure of the poll, so no request of it is served.
func TestPollFoldersRefusesWhatTheContractRefuses(t *testing.T) {
	srv, fc := newFakeCore(t, foldersAnswer())
	b := newBridge(t, srv, fixedStates{})
	for _, limit := range []int{0, -1, workbridgev1.MaxFolderRequestsPerPoll + 1} {
		if _, err := b.PollFolders(context.Background(), limit); err == nil {
			t.Errorf("limit %d accepted", limit)
		}
	}
	if len(fc.calls) != 0 {
		t.Fatalf("a refused limit made %d calls", len(fc.calls))
	}
	bad, _ := newFakeCore(t, foldersAnswer(workbridgev1.FolderRequest{ID: "f1", WorkID: "w", Kind: "rm"}))
	if got, err := newBridge(t, bad, fixedStates{}).PollFolders(context.Background(), 2); err == nil || len(got.Requests) != 0 {
		t.Fatalf("a malformed request: %+v, %v", got, err)
	}
	many, _ := newFakeCore(t, foldersAnswer(
		workbridgev1.FolderRequest{ID: "a", WorkID: "w", Kind: "list"}, workbridgev1.FolderRequest{ID: "b", WorkID: "w", Kind: "list"}))
	if _, err := newBridge(t, many, fixedStates{}).PollFolders(context.Background(), 1); err == nil {
		t.Fatal("an answer past the limit was accepted")
	}
}

// TestAnswerFolderSendsTheAnswerAndKeepsPathsOutOfErrors: a listing and a chosen folder go to the answer route in their wire form;
// an answer that breaks the contract is refused before any call, and the error names no path.
func TestAnswerFolderSendsTheAnswerAndKeepsPathsOutOfErrors(t *testing.T) {
	srv, fc := newFakeCore(t, func(w http.ResponseWriter, _ call) {
		machinehttp.WriteJSON(w, http.StatusOK, workbridgev1.FolderAnswerResponse{Header: wire.V1()})
	})
	b := newBridge(t, srv, fixedStates{})
	err := b.AnswerFolder(context.Background(), workstate.FolderAnswer{ID: "f1", WorkID: "w", Outcome: workstate.FolderOK, Listing: &workstate.FolderListing{
		Dir: "/home/a", Current: workstate.FolderEntry{Name: "a", Stack: &workbridgev1.FolderStack{Names: []string{"python", "/home/a/secret"}}}, Entries: []workstate.FolderEntry{{Name: "proj", Repo: true, Docs: []string{"AGENTS.md"}}}, More: true,
	}})
	if err != nil || len(fc.calls) != 1 || !strings.HasSuffix(fc.calls[0].path, "/hosts/"+testHost+"/work:folders:answer") {
		t.Fatalf("listing: %v calls %+v", err, fc.calls)
	}
	listing, _ := fc.calls[0].body["listing"].(map[string]any)
	entries, _ := listing["entries"].([]any)
	if fc.calls[0].body["id"] != "f1" || listing["dir"] != "/home/a" || listing["more"] != true || len(entries) != 1 {
		t.Fatalf("body: %+v", fc.calls[0].body)
	}
	current, _ := listing["current"].(map[string]any)
	stack, _ := current["stack"].(map[string]any)
	if names, _ := stack["names"].([]any); len(names) != 1 || names[0] != "python" {
		t.Fatalf("current stack: %+v", current)
	}
	if err := b.AnswerFolder(context.Background(), workstate.FolderAnswer{ID: "f2", WorkID: "w", Outcome: workstate.FolderOK, Folder: &workstate.FolderChoice{Name: "proj", Mode: "write", Repo: true, Stack: &workbridgev1.FolderStack{Names: []string{"node"}, Runs: []string{"pnpm"}}}}); err != nil {
		t.Fatal(err)
	}
	folder, _ := fc.calls[1].body["folder"].(map[string]any)
	stack, _ = folder["stack"].(map[string]any)
	if runs, _ := stack["runs"].([]any); len(runs) != 1 || runs[0] != "pnpm" {
		t.Fatalf("choice stack: %+v", folder)
	}
	before := len(fc.calls)
	err = b.AnswerFolder(context.Background(), workstate.FolderAnswer{ID: "f3", WorkID: "w", Outcome: workstate.FolderRefused, Reason: "/home/a/secret"})
	if err == nil || strings.Contains(err.Error(), "/home/a/secret") || len(fc.calls) != before {
		t.Fatalf("a path as a reason: %v, calls %d -> %d", err, before, len(fc.calls))
	}
}

// TestAnswerFolderReportsACoreFailure: a refusal of Core is an error of the call, so the caller may log it; it carries no path.
func TestAnswerFolderReportsACoreFailure(t *testing.T) {
	srv, _ := newFakeCore(t, func(w http.ResponseWriter, _ call) {
		machinehttp.WriteError(w, wire.NewError(wire.CodeForbidden, ""))
	})
	err := newBridge(t, srv, fixedStates{}).AnswerFolder(context.Background(), workstate.FolderAnswer{ID: "f1", WorkID: "w", Outcome: workstate.FolderRefused, Reason: "bad_name"})
	if err == nil || !isCode(err, wire.CodeForbidden) {
		t.Fatalf("got %v", err)
	}
}

// TestAToolsRequestAndAnswerTravelWithoutACommand (IMPL-070 B5b, D-129): a tools request is accepted from Core with the work only,
// and the answer goes to the answer route as a tool list of states and fingerprint prefixes; an answer whose fingerprint is not a
// hexadecimal prefix, such as a path, is refused before any call.
func TestAToolsRequestAndAnswerTravelWithoutACommand(t *testing.T) {
	srv, fc := newFakeCore(t, func(w http.ResponseWriter, c call) {
		if strings.HasSuffix(c.path, ":answer") {
			machinehttp.WriteJSON(w, http.StatusOK, workbridgev1.FolderAnswerResponse{Header: wire.V1()})
			return
		}
		foldersAnswer(workbridgev1.FolderRequest{ID: "t1", WorkID: "w", Kind: "tools"})(w, c)
	})
	b := newBridge(t, srv, fixedStates{})
	got, err := b.PollFolders(context.Background(), 2)
	if err != nil || len(got.Requests) != 1 || got.Requests[0].Kind != "tools" {
		t.Fatalf("poll: %+v %v", got, err)
	}
	tools := []workstate.FolderToolState{{Role: "dev", Name: "deploy", ChangesState: true, State: workstate.ToolRefused, Digest: "abcdef012345"}}
	if err := b.AnswerFolder(context.Background(), workstate.FolderAnswer{ID: "t1", WorkID: "w", Outcome: workstate.FolderOK, Tools: &tools}); err != nil {
		t.Fatal(err)
	}
	list, _ := fc.calls[len(fc.calls)-1].body["tools"].(map[string]any)
	items, _ := list["tools"].([]any)
	first, _ := items[0].(map[string]any)
	if len(items) != 1 || first["role"] != "dev" || first["state"] != "refused" || first["digest"] != "abcdef012345" || first["command"] != nil {
		t.Fatalf("body: %+v", fc.calls[len(fc.calls)-1].body)
	}
	before := len(fc.calls)
	bad := []workstate.FolderToolState{{Role: "dev", Name: "deploy", State: workstate.ToolAllowed, Digest: "/home/a/bin/deploy"}}
	if err := b.AnswerFolder(context.Background(), workstate.FolderAnswer{ID: "t2", WorkID: "w", Outcome: workstate.FolderOK, Tools: &bad}); err == nil || len(fc.calls) != before {
		t.Fatalf("a path as a fingerprint: %v calls %d -> %d", err, before, len(fc.calls))
	}
}

func TestTrialRequestAndAcceptedTreeCrossTheBridge(t *testing.T) {
	srv, fc := newFakeCore(t, func(w http.ResponseWriter, c call) {
		if strings.HasSuffix(c.path, ":answer") {
			machinehttp.WriteJSON(w, http.StatusOK, workbridgev1.FolderAnswerResponse{Header: wire.V1()})
			return
		}
		foldersAnswer(workbridgev1.FolderRequest{ID: "ask", WorkID: "work", Kind: workbridgev1.FolderKindProject, Trial: true})(w, c)
	})
	b := newBridge(t, srv, fixedStates{})
	got, err := b.PollFolders(t.Context(), 1)
	if err != nil || len(got.Requests) != 1 || !got.Requests[0].Trial {
		t.Fatalf("request: %+v, %v", got, err)
	}
	p := &workbridgev1.ProjectBrief{
		Name: "shop", Key: strings.Repeat("a", 32), Repo: true, AcceptedTree: strings.Repeat("b", 64),
		Runs: []workbridgev1.ProjectRun{{Name: "test", Dir: ".", At: "2026-12-26T12:00:00Z", OK: true, Tree: strings.Repeat("c", 64)}},
	}
	if err := b.AnswerFolder(t.Context(), workstate.FolderAnswer{ID: "ask", WorkID: "work", Outcome: workstate.FolderOK, Project: p}); err != nil {
		t.Fatal(err)
	}
	body, _ := fc.calls[len(fc.calls)-1].body["project"].(map[string]any)
	if body["acceptedTree"] != p.AcceptedTree {
		t.Fatalf("project answer: %+v", body)
	}
}
