package worksqlite

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// TestCutTextKeepsTheLongestPrefixAtAUTF8Boundary checks the pure cut of a long text: a multi-byte rune that
// straddles the bound moves the cut back to its first byte, a rune that starts at the bound stays whole, and the
// size and the digest always describe the full text.
func TestCutTextKeepsTheLongestPrefixAtAUTF8Boundary(t *testing.T) {
	const limit = workbridgev1.MaxTextBytes
	straddle := strings.Repeat("a", limit-1) + "é" // é is two bytes, the second one at index limit
	got := cutText(straddle)
	if !got.Truncated || got.Text != strings.Repeat("a", limit-1) || !utf8.ValidString(got.Text) {
		t.Fatalf("straddling rune: truncated=%v prefix length %d", got.Truncated, len(got.Text))
	}
	if got.Size != len(straddle) || got.SHA256 != digestOf(straddle) {
		t.Fatalf("straddling rune: size %d or digest describe a different text", got.Size)
	}

	starts := strings.Repeat("a", limit) + "é" // the second byte of é is at limit+1, its first byte at limit
	got = cutText(starts)
	if !got.Truncated || len(got.Text) != limit || !utf8.ValidString(got.Text) {
		t.Fatalf("rune starting at the bound: truncated=%v prefix length %d", got.Truncated, len(got.Text))
	}

	exact := strings.Repeat("b", limit)
	if got := cutText(exact); got.Truncated || got.Text != exact || got.Size != limit {
		t.Fatalf("text of exactly the bound was cut: truncated=%v length %d", got.Truncated, len(got.Text))
	}
}

// digestOf returns the hex sha256 of s, the form of the digests of payload texts.
func digestOf(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

// TestSnapshotChunksCutByEntityCount checks review B3b-machine Assignment: a state with more short attempts than
// workbridgev1.MaxPayloadListEntries is cut into chunks that each hold at most that many attempts, and every chunk stays
// within the payload bound, so Core accepts each one.
func TestSnapshotChunksCutByEntityCount(t *testing.T) {
	const n = workbridgev1.MaxPayloadListEntries + 1
	st := work.State{Work: work.Work{ID: "w"}, NextSeq: 2}
	for i := range n {
		st.Attempts = append(st.Attempts, work.Attempt{
			ID: fmt.Sprintf("a-%05d", i), ItemID: "i", Generation: int64(i + 1),
			ExecutionRequestID: fmt.Sprintf("ex-%05d", i), ParticipantID: "p", Outcome: work.OutcomeFailed,
		})
	}
	chunks, err := snapshotChunks(st)
	if err != nil {
		t.Fatalf("snapshot chunks: %v", err)
	}
	if len(chunks) != 2 {
		t.Fatalf("%d chunks for %d attempts, want 2 cut by count", len(chunks), n)
	}
	total := 0
	for i, raw := range chunks {
		var c snapshotChunk
		if err := json.Unmarshal(raw, &c); err != nil {
			t.Fatalf("chunk %d: %v", i, err)
		}
		if len(c.Attempts) > workbridgev1.MaxPayloadListEntries {
			t.Fatalf("chunk %d holds %d attempts, more than %d", i, len(c.Attempts), workbridgev1.MaxPayloadListEntries)
		}
		if len(raw) > workbridgev1.MaxEventPayloadBytes {
			t.Fatalf("chunk %d of %d bytes exceeds the payload bound", i, len(raw))
		}
		total += len(c.Attempts)
	}
	if total != n {
		t.Fatalf("chunks carry %d attempts, want %d", total, n)
	}
}

// TestTransitionPayloadRefusesListsBeyondTheBound checks that a transition which changes more entities of one kind than
// Core accepts is refused before it is encoded, and that a transition at the bound is encoded.
func TestTransitionPayloadRefusesListsBeyondTheBound(t *testing.T) {
	build := func(n int) work.State {
		st := work.State{Work: work.Work{ID: "w"}, NextSeq: 2}
		for i := range n {
			st.Attempts = append(st.Attempts, work.Attempt{ID: fmt.Sprintf("a-%05d", i), ItemID: "i", ExecutionRequestID: fmt.Sprintf("ex-%05d", i), ParticipantID: "p"})
		}
		return st
	}
	prev := work.State{Work: work.Work{ID: "w"}, NextSeq: 2}
	if _, err := encodeChanges(changedPayload(prev, true, build(workbridgev1.MaxPayloadListEntries+1))); !errors.Is(err, errPayloadBound) {
		t.Fatalf("a list of %d entities: err %v, want the payload bound", workbridgev1.MaxPayloadListEntries+1, err)
	}
	if _, err := encodeChanges(changedPayload(prev, true, build(workbridgev1.MaxPayloadListEntries))); err != nil {
		t.Fatalf("a list at the bound: %v", err)
	}
}

// TestTransitionPayloadRefusesDependenciesBeyondTheBound checks that an item whose dependencies exceed
// workbridgev1.MaxDependsOn is refused, as Core refuses it on ingest, and that an item at the bound is encoded.
func TestTransitionPayloadRefusesDependenciesBeyondTheBound(t *testing.T) {
	item := func(n int) statePayload {
		sp := emptyStatePayload()
		sp.Items = []itemPayload{itemOf(0, work.Item{ID: "i1", DependsOn: make([]string, n)}, false)}
		return sp
	}
	if _, err := encodeChanges(item(workbridgev1.MaxDependsOn + 1)); !errors.Is(err, errPayloadBound) {
		t.Fatalf("%d dependencies: err %v, want the payload bound", workbridgev1.MaxDependsOn+1, err)
	}
	if _, err := encodeChanges(item(workbridgev1.MaxDependsOn)); err != nil {
		t.Fatalf("%d dependencies: %v", workbridgev1.MaxDependsOn, err)
	}
}

// TestDomainAndBridgeDependencyBoundsAgree pins the domain's dependency bound to the bridge's, so a state the domain
// accepts always projects.
func TestDomainAndBridgeDependencyBoundsAgree(t *testing.T) {
	if work.MaxDependsOn != workbridgev1.MaxDependsOn {
		t.Fatalf("domain MaxDependsOn %d, bridge %d", work.MaxDependsOn, workbridgev1.MaxDependsOn)
	}
}
