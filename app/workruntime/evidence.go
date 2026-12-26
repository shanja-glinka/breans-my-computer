package workruntime

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// externalTool reports whether a run of the tool may change something outside the copy of the Work, so that an attempt cut off after it began waits
// for a word of the owner (D-245). What the author says of the tool counts only when the computer trusts the author. The commands of the program of
// this computer and the ones that write into the copy alone are known; every other command that changes something is external.
func externalTool(exec ToolExecutor, tool workstate.StoredTool) bool {
	if tool.Foreign == nil || *tool.Foreign {
		return true
	}
	if runsProject(exec, tool.Tool) {
		return false
	}
	if words := strings.Fields(tool.Tool.Command); len(words) > 1 {
		switch words[0] {
		case "workcore":
			if words[1] == "doc" || words[1] == "video" {
				return false
			}
		case "git":
			switch workstate.GitSubcommand(tool.Tool.Command) {
			case "init", "add", "commit":
				return false
			}
		}
	}
	return tool.Tool.ChangesState
}

// externalQueue lets one external call of an attempt run at a time, so that at most one of them can be left without a known end (D-245).
type externalQueue struct {
	mu    sync.Mutex
	turns map[string]*externalTurn
}

type externalTurn struct {
	slot  chan struct{}
	users int
}

// enter waits for the turn of a call of the attempt and returns what ends it.
func (q *externalQueue) enter(ctx context.Context, executionID string) (leave func(), err error) {
	q.mu.Lock()
	if q.turns == nil {
		q.turns = map[string]*externalTurn{}
	}
	t := q.turns[executionID]
	if t == nil {
		t = &externalTurn{slot: make(chan struct{}, 1)}
		q.turns[executionID] = t
	}
	t.users++
	q.mu.Unlock()
	forget := func() {
		q.mu.Lock()
		defer q.mu.Unlock()
		t.users--
		if t.users == 0 {
			delete(q.turns, executionID)
		}
	}
	select {
	case t.slot <- struct{}{}:
		return func() { <-t.slot; forget() }, nil
	case <-ctx.Done():
		forget()
		return nil, ctx.Err()
	}
}

// busy reports an attempt with an external call that runs or waits.
func (q *externalQueue) busy(executionID string) bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.turns[executionID] != nil
}

// AttemptFacts reads what this computer knows of an attempt that was cut off (D-245): its calls of tools, the folder it worked in, and whether its
// run is over.
type AttemptFacts struct {
	tools    workstate.RoleToolStore
	folders  folderReader
	executor workstate.Executor
	clock    func() int64

	mu    sync.Mutex
	asked map[string]int64
}

// NewAttemptFacts wires the reader to the record of the calls and to the folders. The executor tells the end of a run; without one no end is proved.
// nowMs is the clock of the computer in milliseconds.
func NewAttemptFacts(tools workstate.RoleToolStore, folders folderReader, executor workstate.Executor, nowMs func() int64) *AttemptFacts {
	return &AttemptFacts{tools: tools, folders: folders, executor: executor, clock: nowMs, asked: map[string]int64{}}
}

// of returns the evidence of an attempt. A failure is one of the store, and then nothing is decided.
func (f *AttemptFacts) of(ctx context.Context, st work.State, executionID string, ended bool) (*work.Evidence, error) {
	path, mode, _, err := f.folders.Folder(ctx, st.Work.ID)
	if err != nil {
		return nil, fmt.Errorf("read the folder of an attempt: %w", err)
	}
	calls, err := f.tools.ToolCalls(ctx, st.Work.ID)
	if err != nil {
		return nil, err
	}
	tools, err := f.tools.RoleTools(ctx, st.Work.ID, "")
	if err != nil {
		return nil, err
	}
	return workstate.AttemptEvidence(st, executionID, workstate.WorkFolder{Path: path, Mode: mode}, calls, tools, ended), nil
}

// localRuns tells the end of the turns of the local assistant lane, which Core knows nothing about; the store of the works implements it.
type localRuns interface {
	AssistantRunEnded(ctx context.Context, executionID string) (local, ended bool, err error)
}

// runEndAsked is how often the end of one run is asked for while something waits for it, in milliseconds, and runEndTimeout bounds one ask.
const (
	runEndAsked   = 5_000
	runEndTimeout = 3 * time.Second
)

// ask tells whether the run of the execution request is over. Core answers with a final word only for a run whose process ended, or that the host
// proved gone after a restart; every other answer proves nothing.
func (f *AttemptFacts) ask(ctx context.Context, executionID string) bool {
	if runs, ok := f.tools.(localRuns); ok {
		if local, ended, err := runs.AssistantRunEnded(ctx, executionID); err != nil || local {
			return err == nil && ended
		}
	}
	if f.executor == nil {
		return false
	}
	ctx, cancel := context.WithTimeout(ctx, runEndTimeout)
	defer cancel()
	rep, err := f.executor.Status(ctx, executionID)
	return err == nil && rep.ExecutionRequestID == executionID && runEnded(rep.Status)
}

// ended is ask for a caller that looks again and again: between two asks the end is not proved.
func (f *AttemptFacts) ended(ctx context.Context, executionID string) bool {
	if f == nil {
		return false
	}
	f.mu.Lock()
	last, asked := f.asked[executionID]
	now := f.clock()
	if asked && now >= last && now-last < runEndAsked {
		f.mu.Unlock()
		return false
	}
	f.asked[executionID] = now
	f.mu.Unlock()
	if !f.ask(ctx, executionID) {
		return false
	}
	f.mu.Lock()
	delete(f.asked, executionID)
	f.mu.Unlock()
	return true
}

// runEnded reports a status that is itself the proof of the end of the run.
func runEnded(status workstate.ExecutionStatus) bool {
	return status == workstate.ExecutionSucceeded || status == workstate.ExecutionFailed || status == workstate.ExecutionCancelled
}

// reconciled returns the evidence of the attempt the owner answers about; nil when this computer has no way to learn the end of a run.
func (f *AttemptFacts) reconciled(ctx context.Context, store workstate.Store, workID, executionID string) (*work.Evidence, error) {
	if f == nil || f.executor == nil {
		return nil, nil //nolint:nilnil // no evidence is an answer of its own
	}
	st, err := store.Load(ctx, workID)
	if errors.Is(err, workstate.ErrUnknownWork) {
		return nil, nil //nolint:nilnil // the command is refused for its own reason
	}
	if err != nil {
		return nil, err
	}
	return f.of(ctx, st, executionID, f.ask(ctx, executionID))
}

// endedRuns returns the attempts whose end a task waits for after the word of its owner, and that is proved now.
func (f *AttemptFacts) endedRuns(ctx context.Context, st work.State) []string {
	var out []string
	for _, att := range st.Attempts {
		if att.Outcome == work.OutcomeUnknownEffect && att.ReconciledOutcome != "" && f.ended(ctx, att.ExecutionRequestID) {
			out = append(out, att.ExecutionRequestID)
		}
	}
	return out
}

// lastCalls lists the last calls of the attempt with their outcomes for the next one.
func lastCalls(executionID string, calls []workstate.ToolCall, limit int) []string {
	var out []string
	for _, call := range calls {
		if call.ExecutionRequestID != executionID {
			continue
		}
		out = append(out, call.ToolName+": "+call.Outcome)
	}
	if len(out) > limit {
		out = append([]string{fmt.Sprintf("%d earlier calls", len(out)-limit)}, slices.Clone(out[len(out)-limit:])...)
	}
	return out
}
