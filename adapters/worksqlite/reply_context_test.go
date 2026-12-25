package worksqlite_test

import (
	"context"
	"reflect"
	"strings"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// TestReplyContextOfAMessageAndItsResourcesRoundTripAndSurviveARestart (IMPL-071 P8): the context of a message is stored once, with the message,
// and loaded as it was written; a reply resource keeps the id of the quoted message it belongs to and settles like any file; a message with no
// context loads with none.
func TestReplyContextOfAMessageAndItsResourcesRoundTripAndSurviveARestart(t *testing.T) {
	ctx := context.Background()
	dir := dataDir(t)
	store := openStore(t, dir)
	want := fileState()
	want.Messages[0].Reply = &work.ReplyContext{Entries: []work.ReplyEntry{
		{
			ID: "q0", State: work.ReplyLive, Revision: 2, Digest: "sha256:aa", AuthorKind: "human", AuthorLabel: "requester", Excerpt: "the report \"quoted\"\nline", Truncated: true,
			Files: []work.ReplyFile{{Name: "orig.xlsx", ContentType: "application/vnd.ms-excel", Bytes: 8, BindingKey: "messenger:q0:m", Ordinal: 0, ID: "00000000-0000-4000-8000-00000000000c"}},
		},
		{ID: "q1", State: work.ReplyDeleted},
	}, More: true}
	want.Files = append(want.Files, work.MessageFile{
		ID: "00000000-0000-4000-8000-00000000000c", MessageID: "m1", Name: "orig.xlsx", ContentType: "application/vnd.ms-excel", Bytes: 8,
		SHA256: strings.Repeat("ab", 32), State: work.FilePending, Of: "q0",
	})
	if _, _, err := store.Apply(ctx, workID, "cmd-1", "fp-1", fixedTransition(want, sampleEvents(), nil)); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		loaded, err := store.Load(ctx, workID)
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(loaded, want) {
			t.Fatalf("load returned\n%+v\nwant\n%+v", loaded.Messages, want.Messages)
		}
		closeStore(t, store)
		store = openStore(t, dir)
	}
	defer closeStore(t, store)
	// The one change a resource has is the one of any file: pending to delivered.
	settled := want
	settled.Files = append([]work.MessageFile(nil), want.Files...)
	settled.Files[len(settled.Files)-1].State = work.FileDelivered
	if _, _, err := store.Apply(ctx, workID, "cmd-2", "fp-2", fixedTransition(settled, nil, nil)); err != nil {
		t.Fatal(err)
	}
	if st, err := store.Load(ctx, workID); err != nil || st.Files[len(st.Files)-1].State != work.FileDelivered || st.Files[len(st.Files)-1].Of != "q0" || st.Messages[0].Reply == nil {
		t.Fatalf("settled load: %+v, %v", st.Files, err)
	}
}
