package hostworker

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/orchv1"
)

type fileChangeSinkFunc func(context.Context, orchv1.FileChangeSync) (orchv1.FileChangeAnswer, error)

func (f fileChangeSinkFunc) SyncFileChanges(ctx context.Context, req orchv1.FileChangeSync) (orchv1.FileChangeAnswer, error) {
	return f(ctx, req)
}

type fileChangeJournalStub struct {
	FileChangeJournal
	shown        []orchv1.FileChange
	held         []string
	results      []orchv1.FileChangeResult
	acknowledged []string
	orders       []string
}

func (j *fileChangeJournalStub) Pending(context.Context) ([]orchv1.FileChange, []string, []orchv1.FileChangeResult, error) {
	return j.shown, j.held, j.results, nil
}

func (j *fileChangeJournalStub) MarkShown(_ context.Context, ids ...string) error {
	j.held = append(j.held, ids...)
	j.shown = slices.DeleteFunc(j.shown, func(c orchv1.FileChange) bool { return slices.Contains(ids, c.ID) })
	return nil
}

func (j *fileChangeJournalStub) MarkResults(_ context.Context, delivered ...orchv1.FileChangeResult) error {
	for _, r := range delivered {
		j.acknowledged = append(j.acknowledged, r.OrderID)
	}
	j.results = slices.DeleteFunc(j.results, func(r orchv1.FileChangeResult) bool { return hasFileChangeResult(delivered, r.ID, r.OrderID) })
	return nil
}

func (j *fileChangeJournalStub) Execute(_ context.Context, order orchv1.FileChangeOrder) (orchv1.FileChangeResult, error) {
	j.orders = append(j.orders, order.OrderID)
	result := orchv1.FileChangeResult{ID: order.ID, OrderID: order.OrderID, State: orchv1.FileChangeApplied}
	j.results = append(j.results, result)
	return result, nil
}

func TestFileChangesResendPartsUntilKnown(t *testing.T) {
	now := time.Now()
	change := orchv1.FileChange{
		ID: "set", RequestID: "request", At: now, UndoUntil: now.Add(time.Hour), State: orchv1.FileChangeWaiting,
		Files: []orchv1.FileChangeFile{{N: 1, Folder: "folder", Path: "list.csv", Kind: "csv"}},
	}
	for n := 1; n <= 1000; n++ {
		change.Items = append(change.Items, orchv1.FileChangeItem{N: n, File: 1, Before: strings.Repeat("я", 300), After: strings.Repeat("ф", 300)})
	}
	j := &fileChangeJournalStub{shown: []orchv1.FileChange{change}}
	seen := make(map[int]bool)
	calls := 0
	var lastItem int
	sink := fileChangeSinkFunc(func(_ context.Context, in orchv1.FileChangeSync) (orchv1.FileChangeAnswer, error) {
		calls++
		if in.Validate() != nil || len(in.Held) != 0 || len(in.Shown) == 0 {
			t.Fatalf("bad multipart request on call %d", calls)
		}
		if calls == 1 {
			return orchv1.FileChangeAnswer{}, errors.New("connection lost")
		}
		for _, part := range in.Shown {
			if seen[part.Part] || len(part.Items) == 0 || part.Items[0].N != lastItem+1 {
				t.Fatalf("unexpected part %d after item %d", part.Part, lastItem)
			}
			lastItem = part.Items[len(part.Items)-1].N
			seen[part.Part] = true
		}
		if lastItem == 1000 {
			return orchv1.FileChangeAnswer{Known: []string{change.ID}}, nil
		}
		return orchv1.FileChangeAnswer{}, nil
	})
	c := NewFileChanges(j, sink, slog.New(slog.DiscardHandler))
	parts := make(map[string]int)
	c.sync(t.Context(), parts)
	if len(parts) != 0 || len(j.held) != 0 {
		t.Fatal("transport failure acknowledged a part")
	}
	c.sync(t.Context(), parts)
	if len(seen) != orchv1.MaxFileChangeShown || len(j.held) != 0 {
		t.Fatal("first batch was marked shown before the whole set was known")
	}
	for i := 0; i < 10 && len(j.held) == 0; i++ {
		c.sync(t.Context(), parts)
	}
	if lastItem != 1000 || !slices.Equal(j.held, []string{change.ID}) || len(j.shown) != 0 {
		t.Fatalf("last item %d, held %v, %d still to show", lastItem, j.held, len(j.shown))
	}
}

func TestFileChangesRetryOutcomeBeforeNextOrder(t *testing.T) {
	j := &fileChangeJournalStub{held: []string{"set"}}
	first := orchv1.FileChangeOrder{ID: "set", OrderID: "apply", Do: orchv1.FileChangeApply}
	second := orchv1.FileChangeOrder{ID: "set", OrderID: "undo", Do: orchv1.FileChangeUndo}
	calls := 0
	sink := fileChangeSinkFunc(func(_ context.Context, in orchv1.FileChangeSync) (orchv1.FileChangeAnswer, error) {
		calls++
		switch calls {
		case 1:
			return orchv1.FileChangeAnswer{Orders: []orchv1.FileChangeOrder{first, second}}, nil
		case 2, 3:
			if !hasFileChangeResult(in.Results, first.ID, first.OrderID) {
				t.Fatal("execution outcome was lost")
			}
			return orchv1.FileChangeAnswer{}, errors.New("connection lost")
		case 4:
			if !hasFileChangeResult(in.Results, first.ID, first.OrderID) {
				t.Fatal("outcome was not retried on restart")
			}
			return orchv1.FileChangeAnswer{Orders: []orchv1.FileChangeOrder{first, second}}, nil
		case 5:
			if !hasFileChangeResult(in.Results, second.ID, second.OrderID) {
				t.Fatal("second outcome was not sent")
			}
			return orchv1.FileChangeAnswer{}, nil
		default:
			t.Fatalf("unexpected sync %d", calls)
			return orchv1.FileChangeAnswer{}, nil
		}
	})
	logger := slog.New(slog.DiscardHandler)
	c := NewFileChanges(j, sink, logger)
	c.sync(t.Context(), make(map[string]int))
	c = NewFileChanges(j, sink, logger)
	c.sync(t.Context(), make(map[string]int))
	if !slices.Equal(j.orders, []string{"apply"}) || len(j.acknowledged) != 0 {
		t.Fatalf("orders %v and acknowledgments %v before confirmed delivery", j.orders, j.acknowledged)
	}
	c.sync(t.Context(), make(map[string]int))
	if !slices.Equal(j.orders, []string{"apply", "undo"}) || !slices.Equal(j.acknowledged, j.orders) || len(j.results) != 0 {
		t.Fatalf("orders %v, acknowledgments %v, remaining results %v", j.orders, j.acknowledged, j.results)
	}
	j.held = nil
	c.sync(t.Context(), make(map[string]int))
}

type fileChangeRunnerStub struct {
	*skillRunnerStub
	run, words string
}

func (r *fileChangeRunnerStub) WithFileChange(ctx context.Context, run, words string) context.Context {
	r.run, r.words = run, words
	return ctx
}

func TestPersonalRoleFileChangePassesOwnerWordsOnlyOnceAllowed(t *testing.T) {
	runner := &fileChangeRunnerStub{skillRunnerStub: &skillRunnerStub{personalRoleRunnerStub: &personalRoleRunnerStub{}}}
	w := &Worker{cfg: Config{HostID: "owner-host", PersonalRoleRunner: runner}}
	tool := orchv1.PersonalRoleTool{
		Name: "file_change", Command: "workcore file change {changes}", WhenToUse: "When requested.", Purpose: "Change a file.", ChangesState: true,
		Arguments: []orchv1.PersonalRoleToolArgument{{Name: "changes", Required: true}},
	}
	env := helperSkillEnvelope(tool)
	call := ports.PersonalRoleToolCall{ToolName: tool.Name, Arguments: map[string]string{"changes": "patch.json"}}
	place := helperPlace{Folder: "/helper", TurnDir: "/turn"}
	ctx := withHelperPlace(t.Context(), place)
	link := &personalRoleLinkStub{reason: "computer_update_required", ownerWords: "private request"}
	result, err := w.callPersonalRoleTool(ctx, nil, link, env, place.Folder, call)
	if err != nil || result.Code != "computer_update_required" || result.Message != fileChangeUpdateText || runner.words != "" || runner.skillCalls != 0 {
		t.Fatal("file change reached the runner after an update refusal, or returned the wrong refusal")
	}
	link.allowed, link.reason = true, ""
	result, err = w.callPersonalRoleTool(ctx, nil, link, env, place.Folder, call)
	if err != nil || result.Code != "computer_update_required" || runner.skillCalls != 0 {
		t.Fatal("server permission let the command run without the local journal")
	}
	w.cfg.FileChanges = NewFileChanges(&fileChangeJournalStub{}, fileChangeSinkFunc(func(context.Context, orchv1.FileChangeSync) (orchv1.FileChangeAnswer, error) {
		return orchv1.FileChangeAnswer{}, nil
	}), slog.New(slog.DiscardHandler))
	result, err = w.callPersonalRoleTool(ctx, nil, link, env, place.Folder, call)
	if err != nil || !result.Allowed || runner.words != link.ownerWords || runner.run != env.AttemptID || runner.skillCalls != 1 {
		t.Fatal("authorized file change did not receive the owner's words")
	}
}
