package worksqlite_test

import (
	"context"
	"reflect"
	"strings"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// outFileState is sampleState with two files an agent attached to its result.
func outFileState() work.State {
	st := sampleState()
	sha := strings.Repeat("cd", 32)
	st.OutFiles = []work.OutFile{
		{ID: "10000000-0000-4000-8000-00000000000a", TextKind: work.OutTextResult, TextID: "a1", Ordinal: 0, Name: "report.txt", ContentType: "text/plain", Bytes: 10, SHA256: sha, State: work.OutFileAnnounced},
		{ID: "10000000-0000-4000-8000-00000000000b", TextKind: work.OutTextResult, TextID: "a1", Ordinal: 1, Name: "again.pdf", ContentType: "application/pdf", Bytes: 5, SHA256: sha, SourceID: "00000000-0000-4000-8000-00000000000a", State: work.OutFileStored},
	}
	return st
}

// The files of an agent's text are stored with the state and loaded as they were written; an announced file is settled once and the state
// survives a restart (a computer that stopped between the journal and the upload finds the file announced); any other change, and a
// removal, is refused.
func TestOutFilesRoundTripSettleOnceAndSurviveARestart(t *testing.T) {
	ctx := context.Background()
	dir := dataDir(t)
	store := openStore(t, dir)
	want := outFileState()
	if _, _, err := store.Apply(ctx, workID, "cmd-1", "fp-1", fixedTransition(want, sampleEvents(), nil)); err != nil {
		t.Fatal(err)
	}
	if loaded, err := store.Load(ctx, workID); err != nil || !reflect.DeepEqual(loaded, want) {
		t.Fatalf("load returned %+v (%v), want %+v", loaded.OutFiles, err, want.OutFiles)
	}
	closeStore(t, store)

	store = openStore(t, dir)
	if st, err := store.Load(ctx, workID); err != nil || len(st.PendingOutFiles()) != 1 || st.PendingOutFiles()[0].ID != want.OutFiles[0].ID {
		t.Fatalf("after the restart: %v, pending %+v", err, st.PendingOutFiles())
	}
	settled := outFileState()
	settled.OutFiles[0].State, settled.OutFiles[0].Reason = work.OutFileFailed, "conflict"
	settled.NextSeq = 13
	ev := []work.Event{{Seq: 12, Kind: work.EventOutFileSettled, ItemID: "i1", CommandRef: "cmd-2", Origin: threadcore.OriginSystem}}
	if _, _, err := store.Apply(ctx, workID, "cmd-2", "fp-2", fixedTransition(settled, ev, nil)); err != nil {
		t.Fatalf("settling an announced file: %v", err)
	}
	if st, _ := store.Load(ctx, workID); st.OutFiles[0].State != work.OutFileFailed || st.OutFiles[0].Reason != "conflict" || st.OutFiles[1].State != work.OutFileStored {
		t.Fatalf("files %+v", st.OutFiles)
	}
	for name, mutate := range map[string]func(*work.State){
		"a settled file changes again": func(s *work.State) { s.OutFiles[0].State, s.OutFiles[0].Reason = work.OutFileStored, "" },
		"a fact is rewritten":          func(s *work.State) { s.OutFiles[1].Name = "other.pdf" },
		"a file leaves":                func(s *work.State) { s.OutFiles = s.OutFiles[:1] },
	} {
		bad := settled
		bad.OutFiles = append([]work.OutFile(nil), settled.OutFiles...)
		mutate(&bad)
		bad.NextSeq = 14
		ev := []work.Event{{Seq: 13, Kind: work.EventOutFileSettled, ItemID: "i1", CommandRef: "cmd-" + name, Origin: threadcore.OriginSystem}}
		if _, _, err := store.Apply(ctx, workID, "cmd-"+name, "fp-"+name, fixedTransition(bad, ev, nil)); err == nil || !strings.Contains(err.Error(), "file") {
			t.Errorf("%s: %v, want a refusal that names the file", name, err)
		}
	}
	closeStore(t, store)
}
