package workapi

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/workruntime"
)

// fakeFolderSet records the folder it is asked to store and answers with a canned view or error.
type fakeFolderSet struct {
	got  workruntime.FolderRequest
	view workruntime.FolderView
	err  error
}

// Execute records the request.
func (f *fakeFolderSet) Execute(_ context.Context, req workruntime.FolderRequest) (workruntime.FolderView, error) {
	f.got = req
	return f.view, f.err
}

// fakeFolderShow answers with a canned view.
type fakeFolderShow struct {
	view workruntime.FolderView
	err  error
}

// Execute returns the view.
func (f *fakeFolderShow) Execute(context.Context, string) (workruntime.FolderView, error) {
	return f.view, f.err
}

// folderServer starts a server with the folder use cases.
func folderServer(t *testing.T, set FolderSetter, show FolderShower) *Client {
	t.Helper()
	path := startServer(t, Deps{Commands: &fakeCommands{}, Registrar: &fakeRegistrar{}, States: &fakeStates{}, Catalog: &fakeCatalog{}, FolderSet: set, FolderShow: show})
	return NewClient(path, 5*time.Second)
}

// TestFolderOperationsRoundTrip checks that the set operation passes the work, path and mode to the use case and returns
// the stored view, and that show returns the view or the absence of a folder.
func TestFolderOperationsRoundTrip(t *testing.T) {
	set := &fakeFolderSet{view: workruntime.FolderView{Path: "/real/proj", Mode: "write", Found: true}}
	client := folderServer(t, set, &fakeFolderShow{view: workruntime.FolderView{Path: "/real/proj", Mode: "write", Found: true}})
	ctx := context.Background()
	got, err := client.SetFolder(ctx, "w1", "/proj", "write")
	if err != nil || got != (FolderAnswer{Found: true, Path: "/real/proj", Mode: "write"}) {
		t.Fatalf("set = %+v err %v", got, err)
	}
	if set.got != (workruntime.FolderRequest{WorkID: "w1", Path: "/proj", Mode: "write"}) {
		t.Fatalf("use case got %+v", set.got)
	}
	if shown, err := client.ShowFolder(ctx, "w1"); err != nil || !shown.Found || shown.Path != "/real/proj" {
		t.Fatalf("show = %+v err %v", shown, err)
	}
	empty := folderServer(t, nil, &fakeFolderShow{})
	if shown, err := empty.ShowFolder(ctx, "w2"); err != nil || shown.Found {
		t.Fatalf("show of none = %+v err %v", shown, err)
	}
}

// TestFolderOperationRefusals checks the refusals: a folder error names its reason word and no path, a registered work
// has its own code, an unavailable operation and a missing work id are invalid requests.
func TestFolderOperationRefusals(t *testing.T) {
	ctx := context.Background()
	remote := func(err error) *RemoteError {
		t.Helper()
		re, ok := errors.AsType[*RemoteError](err)
		if !ok {
			t.Fatalf("err = %v, want a remote refusal", err)
		}
		return re
	}
	folderErr := folderServer(t, &fakeFolderSet{err: &workruntime.FolderError{Reason: workruntime.FolderHome}}, nil)
	_, err := folderErr.SetFolder(ctx, "w1", "/home/x", "read")
	if re := remote(err); re.Code != CodeWorkspaceUnusable || re.Message != "the work folder is refused: "+workruntime.FolderHome {
		t.Fatalf("refusal = %+v", re)
	}
	registered := folderServer(t, &fakeFolderSet{err: workruntime.ErrFolderWorkRegistered}, nil)
	_, err = registered.SetFolder(ctx, "w1", "/p", "read")
	if re := remote(err); re.Code != CodeFolderWorkRegistered {
		t.Fatalf("refusal = %+v", re)
	}
	none := folderServer(t, nil, nil)
	_, err = none.SetFolder(ctx, "w1", "/p", "read")
	if re := remote(err); re.Code != "invalid_request" {
		t.Fatalf("unavailable set = %+v", re)
	}
	_, err = none.ShowFolder(ctx, "w1")
	if re := remote(err); re.Code != "invalid_request" {
		t.Fatalf("unavailable show = %+v", re)
	}
	_, err = folderServer(t, &fakeFolderSet{}, &fakeFolderShow{}).ShowFolder(ctx, "")
	if re := remote(err); re.Code != "invalid_request" {
		t.Fatalf("no work id = %+v", re)
	}
	_, err = folderServer(t, &fakeFolderSet{}, nil).SetFolder(ctx, "w1", "", "read")
	if re := remote(err); re.Code != "invalid_request" {
		t.Fatalf("no path = %+v", re)
	}
}
