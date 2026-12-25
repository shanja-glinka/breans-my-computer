package worksqlite_test

import (
	"context"
	"reflect"
	"strings"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// fileState is sampleState with the files of its message m1: a pending one and one that is delivered already.
func fileState() work.State {
	st := sampleState()
	sha := strings.Repeat("ab", 32)
	st.Files = []work.MessageFile{
		{ID: "00000000-0000-4000-8000-00000000000a", MessageID: "m1", Name: "report.pdf", ContentType: "application/pdf", Bytes: 10, SHA256: sha, State: work.FilePending},
		{ID: "00000000-0000-4000-8000-00000000000b", MessageID: "m1", Name: "notes.txt", ContentType: "text/plain", Bytes: 5, SHA256: sha, State: work.FileDelivered},
	}
	return st
}

// TestMessageFilesRoundTripSettleOnceAndSurviveARestart: the files of a message are stored with the message and loaded as they were
// written; a pending file is settled once, to delivered or to failed with its reason, and the state is the same after the store is
// reopened (the computer that stopped between the accept and the download finds the file pending); any other change, and a removal,
// is refused.
func TestMessageFilesRoundTripSettleOnceAndSurviveARestart(t *testing.T) {
	ctx := context.Background()
	dir := dataDir(t)
	store := openStore(t, dir)
	want := fileState()
	if _, _, err := store.Apply(ctx, workID, "cmd-1", "fp-1", fixedTransition(want, sampleEvents(), nil)); err != nil {
		t.Fatal(err)
	}
	loaded, err := store.Load(ctx, workID)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(loaded, want) {
		t.Fatalf("load returned %+v, want %+v", loaded.Files, want.Files)
	}
	closeStore(t, store)

	store = openStore(t, dir)
	if st, err := store.Load(ctx, workID); err != nil || len(st.PendingFiles()) != 1 || st.PendingFiles()[0].ID != want.Files[0].ID {
		t.Fatalf("after the restart: %v, pending %+v", err, st.PendingFiles())
	}
	settled := fileState()
	settled.Files[0].State, settled.Files[0].Reason = work.FileFailed, "bytes_mismatch"
	settled.NextSeq = 13
	ev := []work.Event{{Seq: 12, Kind: work.EventFileSettled, ItemID: "i1", CommandRef: "cmd-2", Origin: threadcore.OriginSystem}}
	if _, _, err := store.Apply(ctx, workID, "cmd-2", "fp-2", fixedTransition(settled, ev, nil)); err != nil {
		t.Fatalf("settling a pending file: %v", err)
	}
	if st, _ := store.Load(ctx, workID); st.Files[0].State != work.FileFailed || st.Files[0].Reason != "bytes_mismatch" || st.Files[1].State != work.FileDelivered {
		t.Fatalf("files %+v", st.Files)
	}

	for name, mutate := range map[string]func(*work.State){
		"a settled file changes again": func(s *work.State) { s.Files[0].State, s.Files[0].Reason = work.FileDelivered, "" },
		"a fact is rewritten":          func(s *work.State) { s.Files[1].Name = "other.txt" },
		"a file leaves":                func(s *work.State) { s.Files = s.Files[:1] },
	} {
		bad := settled
		bad.Files = append([]work.MessageFile(nil), settled.Files...)
		mutate(&bad)
		bad.NextSeq = 14
		ev := []work.Event{{Seq: 13, Kind: work.EventFileSettled, ItemID: "i1", CommandRef: "cmd-" + name, Origin: threadcore.OriginSystem}}
		if _, _, err := store.Apply(ctx, workID, "cmd-"+name, "fp-"+name, fixedTransition(bad, ev, nil)); err == nil || !strings.Contains(err.Error(), "file") {
			t.Errorf("%s: %v, want a refusal that names the file", name, err)
		}
	}
	closeStore(t, store)
}
