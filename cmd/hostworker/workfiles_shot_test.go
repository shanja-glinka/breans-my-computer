package main

import (
	"context"
	"encoding/json"
	"image"
	"image/png"
	"os"
	"path/filepath"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/hostworker"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/projectjobs"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/workruntime"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// A participant that only reads the project and handed in no picture gets the one of the page it looked at in this very attempt. The look of
// another attempt is not taken, a writer is given none, and without a picture the hand-in goes on.
func TestTheCheckerHandsInThePictureOfTheAttempt(t *testing.T) {
	r := newOutRig(t)
	store, err := projectjobs.OpenStore(filepath.Join(t.TempDir(), "jobs"), nil)
	if err != nil {
		t.Fatal(err)
	}
	jobs := &projectjobs.Service{Store: store}
	look := func(execution string) {
		t.Helper()
		job, err := jobs.Submit(t.Context(), projectjobs.Request{Kind: projectjobs.KindLook, Work: "w", ExecutionID: execution, Page: &projectjobs.Page{}})
		if err != nil {
			t.Fatal(err)
		}
		f, err := os.Create(store.Files(job.Request.ID).Cover)
		if err != nil {
			t.Fatal(err)
		}
		if err := png.Encode(f, image.NewRGBA(image.Rect(0, 0, 400, 300))); err != nil {
			t.Fatal(err)
		}
		_ = f.Close()
		if _, err := store.Update(job.Request.ID, func(st *projectjobs.State) bool {
			st.Status, st.Page = projectjobs.StatusDone, &projectjobs.PageSeen{}
			return true
		}); err != nil {
			t.Fatal(err)
		}
	}
	r.transfer.SetPageShot(func(workID, execution string) ([]byte, bool) {
		return workruntime.AttemptPicture(jobs, workID, execution)
	})
	resolve := func(id string, on bool, files ...map[string]string) []workbridgev1.ActionFile {
		t.Helper()
		got, refusal := r.files.ResolveFiles(context.Background(), r.env, r.ws, on, prepare(t, id, files...))
		if refusal != nil {
			t.Fatalf("%s: %+v", id, refusal)
		}
		return resolvedFiles(t, got)
	}
	r.ws.Mode = workbridgev1.WorkspaceRead
	look("another")
	if files := resolve("r1", true); len(files) != 0 {
		t.Fatalf("the picture of another attempt: %+v", files)
	}
	look("req-1")
	r.write(t, r.folder, "check.txt", "all green")
	r.write(t, r.folder, "own.png", "a picture")
	files := resolve("r2", true, map[string]string{"path": "check.txt"})
	if len(files) != 2 || files[1].Name != "Снимок страницы.jpg" || files[1].ContentType != "image/jpeg" || files[1].FileID != work.OutFileID("req-1", "r2", 1) || files[1].Bytes == 0 || len(files[1].SHA256) != 64 {
		t.Fatalf("files %+v", files)
	}
	if again := resolve("r2", true, map[string]string{"path": "check.txt"}); again[1] != files[1] {
		t.Fatalf("a repeat of the request made another file: %+v", again[1])
	}
	if files := resolve("r3", true, map[string]string{"path": "own.png"}); len(files) != 1 {
		t.Fatalf("a second picture beside the one of the agent: %+v", files)
	}
	if files := resolve("r4", false); len(files) != 0 {
		t.Fatalf("a computer that takes no files attached one: %+v", files)
	}
	call := prepare(t, "r5")
	call.Args, _ = json.Marshal(map[string]any{"request_id": "r5", "action": map[string]any{"action": "review_verdict", "verdict": "approved"}})
	if got, refusal := r.files.ResolveFiles(context.Background(), r.env, r.ws, true, call); refusal != nil || len(resolvedFiles(t, got)) != 1 {
		t.Fatalf("a verdict without the picture: %+v", refusal)
	}
	r.ws.Mode = workbridgev1.WorkspaceWrite
	if files := resolve("r6", true); len(files) != 0 {
		t.Fatalf("a writer was given a picture: %+v", files)
	}
	r.ws.Mode = workbridgev1.WorkspaceRead
	r.transfer.SetPageShot(hostworker.PageShot(func(string, string) ([]byte, bool) { return nil, false }))
	if files := resolve("r7", true); len(files) != 0 {
		t.Fatalf("files %+v", files)
	}
}
