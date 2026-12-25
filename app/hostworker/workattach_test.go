package hostworker_test

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"testing"

	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workskillv1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/hostworker"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// pagedCaller answers the list of files of a turn in pages, as the work core does: each page carries the version and the cursor of the next.
type pagedCaller struct {
	mu    sync.Mutex
	pages [][]string // the ids of the delivered files of each page
	// staleOnce makes the second page of the first pass answer native_read_stale.
	staleOnce bool
	calls     []workskillv1.ReadArgs
}

func (c *pagedCaller) OpenParticipant(context.Context, ports.WorkParticipantBinding, string, []string) ([]ports.WorkParticipantReceiptNotice, error) {
	return nil, nil
}

func (c *pagedCaller) CloseParticipant(context.Context, ports.WorkParticipantBinding) error {
	return nil
}

func (c *pagedCaller) CloseParticipantUnstarted(context.Context, ports.WorkParticipantBinding) error {
	return nil
}

func (c *pagedCaller) ParticipantCall(_ context.Context, _ ports.WorkParticipantBinding, call ports.WorkParticipantCall) (ports.WorkParticipantResponse, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	var args workskillv1.ReadArgs
	if err := json.Unmarshal(call.Args, &args); err != nil {
		return ports.WorkParticipantResponse{}, err
	}
	c.calls = append(c.calls, args)
	index := 0
	if args.Cursor != "" {
		if _, err := fmt.Sscanf(args.Cursor, "page-%d", &index); err != nil {
			return ports.WorkParticipantResponse{Status: string(workskillv1.StatusRefused), Code: "bad_cursor"}, nil
		}
	}
	if args.Version != "" && args.Version != "v1" {
		return ports.WorkParticipantResponse{Status: string(workskillv1.StatusRefused), Code: work.NativeReadStaleCode}, nil
	}
	if c.staleOnce && index == 1 {
		c.staleOnce = false
		return ports.WorkParticipantResponse{Status: string(workskillv1.StatusRefused), Code: work.NativeReadStaleCode}, nil
	}
	page := struct {
		Version     string
		NextCursor  string
		Attachments []map[string]any
	}{Version: "v1"}
	for i, id := range c.pages[index] {
		page.Attachments = append(page.Attachments, map[string]any{"ID": id, "MessageID": "m", "Name": id + ".txt", "ContentType": "text/plain", "Bytes": 1, "State": "delivered", "MessageSeq": index*10 + i})
	}
	if index+1 < len(c.pages) {
		page.NextCursor = fmt.Sprintf("page-%d", index+1)
	}
	raw, _ := json.Marshal(page)
	return ports.WorkParticipantResponse{Status: string(workskillv1.StatusApplied), Data: raw}, nil
}

func stageWithPages(t *testing.T, c *pagedCaller) hostworker.StagedWorkFiles {
	t.Helper()
	tr, err := hostworker.NewWorkFileTransfer(&dirStore{dir: t.TempDir()}, &scriptedClient{}, hostworker.WorkFileRetry{Attempts: 1})
	if err != nil {
		t.Fatal(err)
	}
	env := ports.Envelope{AttemptID: "host-a1"}
	env.Payload.WorkAttempt = &workskillv1.AttemptRef{WorkID: "w", ExecutionRequestID: "ex"}
	return hostworker.NewWorkTurnFiles(tr, c, slog.New(slog.DiscardHandler)).Stage(context.Background(), env, nil, t.TempDir(), 1<<20)
}

// TestTurnReadsEveryPageOfTheListOfFiles: the list of the files of a turn is read to its last page with the version and the cursor each
// page returned, so a file on a later page is named in the note like one on the first.
func TestTurnReadsEveryPageOfTheListOfFiles(t *testing.T) {
	c := &pagedCaller{pages: [][]string{{"f0", "f1"}, {"f2", "f3"}, {"f4"}}}
	staged := stageWithPages(t, c)
	for _, id := range []string{"f0", "f1", "f2", "f3", "f4"} {
		if !strings.Contains(staged.Note, id) {
			t.Errorf("the file %s of the page %v is lost: note %q", id, c.pages, staged.Note)
		}
	}
	if len(c.calls) != 3 || c.calls[0].Cursor != "" || c.calls[1].Cursor != "page-1" || c.calls[1].Version != "v1" || c.calls[2].Cursor != "page-2" {
		t.Fatalf("the calls: %+v", c.calls)
	}
	ids := map[string]bool{}
	for _, a := range c.calls {
		if ids[a.RequestID] {
			t.Errorf("request id %s used twice", a.RequestID)
		}
		ids[a.RequestID] = true
	}
	// The newest message is first, across the pages.
	if i4, i0 := strings.Index(staged.Note, "f4"), strings.Index(staged.Note, "f0"); i4 > i0 {
		t.Errorf("the files are not newest first across the pages: %q", staged.Note)
	}
}

// TestListThatChangesBetweenPagesIsReadAgainFromItsStart: a page answered as stale restarts the read, and the second pass is the whole list.
func TestListThatChangesBetweenPagesIsReadAgainFromItsStart(t *testing.T) {
	c := &pagedCaller{pages: [][]string{{"f0"}, {"f1"}}, staleOnce: true}
	staged := stageWithPages(t, c)
	if !strings.Contains(staged.Note, "f0") || !strings.Contains(staged.Note, "f1") {
		t.Fatalf("note %q after a restart", staged.Note)
	}
	if len(c.calls) != 4 || c.calls[2].Cursor != "" {
		t.Fatalf("the read did not restart from its start: %+v", c.calls)
	}
}
