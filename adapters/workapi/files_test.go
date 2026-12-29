package workapi

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workv1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/workruntime"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// TestPendingFilesAreListedAndSettledThroughTheSocket: the host worker of this computer asks which files the core still waits for, and
// tells the core the outcome of each as a command of a service actor named by the file; a bad request is refused.
func TestPendingFilesAreListedAndSettledThroughTheSocket(t *testing.T) {
	sha := strings.Repeat("ab", 32)
	st := work.State{Work: work.Work{ID: "w1"}, Files: []work.MessageFile{
		{ID: "00000000-0000-4000-8000-00000000000a", MessageID: "m1", Name: "a.txt", Bytes: 3, SHA256: sha, State: work.FilePending},
		{ID: "00000000-0000-4000-8000-00000000000b", MessageID: "m1", Name: "b.txt", Bytes: 4, SHA256: sha, State: work.FileDelivered},
	}}
	commands := &fakeCommands{res: workruntime.CommandResult{Receipt: workstate.Receipt{CommandID: "c"}}}
	client := NewClient(startServer(t, Deps{Commands: commands, Registrar: &fakeRegistrar{}, States: &fakeStates{st: st}, Catalog: &fakeCatalog{ids: []string{"w1"}}}), 5*time.Second)
	ctx := context.Background()

	files, err := client.PendingFiles(ctx)
	if err != nil || len(files) != 1 || files[0] != (workv1.PendingFile{WorkID: "w1", FileID: "00000000-0000-4000-8000-00000000000a", MessageID: "m1", Bytes: 3, SHA256: sha}) {
		t.Fatalf("pending files: %+v, %v", files, err)
	}
	if err := client.SettleFile(ctx, "w1", "file-a-delivered", files[0].FileID, true, ""); err != nil {
		t.Fatalf("settle: %v", err)
	}
	req := commands.last()
	in, ok := req.Op.(work.SettleFileInput)
	if !ok || in.FileID != files[0].FileID || !in.Delivered || req.WorkID != "w1" || req.CommandID != "file-a-delivered" || req.Actor == "" || req.Actor == "owner" {
		t.Fatalf("command %+v", req)
	}
	if err := client.SettleFile(ctx, "w1", "file-a-failed", files[0].FileID, false, "bytes_mismatch"); err != nil {
		t.Fatalf("settle failed: %v", err)
	}
	if in := commands.last().Op.(work.SettleFileInput); in.Delivered || in.Reason != "bytes_mismatch" {
		t.Fatalf("failed outcome %+v", in)
	}
	for name, call := range map[string]func() error{
		"no work":    func() error { return client.SettleFile(ctx, "", "c", files[0].FileID, true, "") },
		"no command": func() error { return client.SettleFile(ctx, "w1", "", files[0].FileID, true, "") },
	} {
		if err := call(); err == nil {
			t.Errorf("%s: not refused", name)
		}
	}
	if resp, err := client.Do(ctx, workv1.Request{Op: OpPendingFiles, WorkID: "w1"}); err != nil || resp.Error == nil || resp.Error.Code != workv1.CodeInvalidRequest {
		t.Fatalf("pending_files with an argument: %+v, %v", resp, err)
	}
}

// TestOutboundAndKnownFilesAreListedThroughTheSocket: the lists of the files of agents' texts and of every known file come back through
// the real client, whose check of an answer must know both operations: an answer it refused left every file of an agent announced for
// ever (found by the live run of 16 November 2026), and the sweep of the store without its facts.
func TestOutboundAndKnownFilesAreListedThroughTheSocket(t *testing.T) {
	sha := strings.Repeat("cd", 32)
	out := work.OutFile{ID: "00000000-0000-4000-8000-00000000000c", TextKind: "result", TextID: "a1", Name: "report.txt", Bytes: 5, SHA256: sha, State: work.OutFileAnnounced}
	st := work.State{Work: work.Work{ID: "w1"}, OutFiles: []work.OutFile{out}}
	for name, state := range map[string]work.State{"with files": st, "empty": {Work: work.Work{ID: "w1"}}} {
		client := NewClient(startServer(t, Deps{Commands: &fakeCommands{}, Registrar: &fakeRegistrar{}, States: &fakeStates{st: state}, Catalog: &fakeCatalog{ids: []string{"w1"}}}), 5*time.Second)
		pending, err := client.PendingOutFiles(context.Background())
		if err != nil {
			t.Fatalf("%s: pending out files: %v", name, err)
		}
		known, err := client.KnownFiles(context.Background())
		if err != nil {
			t.Fatalf("%s: known files: %v", name, err)
		}
		if name == "empty" {
			if len(pending) != 0 || len(known) != 0 {
				t.Fatalf("empty: %+v %+v", pending, known)
			}
			continue
		}
		if len(pending) != 1 || pending[0] != (workv1.PendingOutFile{WorkID: "w1", FileID: out.ID, Bytes: 5, SHA256: sha}) {
			t.Fatalf("pending out files: %+v", pending)
		}
		if len(known) != 1 || known[0].FileID != out.ID {
			t.Fatalf("known files: %+v", known)
		}
	}
}

type transcriptStore struct{}

func (transcriptStore) FileTranscript(_ context.Context, workID, fileID string, finish *workv1.FileTranscript) (workv1.FileTranscript, error) {
	if finish == nil {
		return workv1.FileTranscript{State: "working", Lease: workID + "/" + fileID}, nil
	}
	return workv1.FileTranscript{State: "done", Text: finish.Text, ProcessedMs: finish.ProcessedMs}, nil
}

func TestFileTranscriptStaysOnTheWorkSocket(t *testing.T) {
	client := NewClient(startServer(t, Deps{Commands: &fakeCommands{}, Registrar: &fakeRegistrar{}, States: &fakeStates{}, Catalog: &fakeCatalog{}, Transcripts: transcriptStore{}}), 5*time.Second)
	got, err := client.FileTranscript(t.Context(), "work", "audio", nil)
	if err != nil || got.Lease != "work/audio" {
		t.Fatalf("begin: %+v %v", got, err)
	}
	finish := workv1.FileTranscript{Text: "local", ProcessedMs: 1000}
	if _, err := client.FileTranscript(t.Context(), "work", "audio", &finish); err == nil {
		t.Fatal("accepted a finish without a lease")
	}
	finish.Lease = got.Lease
	got, err = client.FileTranscript(t.Context(), "work", "audio", &finish)
	if err != nil || got.State != "done" || got.Text != finish.Text || got.ProcessedMs != 1000 {
		t.Fatalf("finish: %+v %v", got, err)
	}
}
