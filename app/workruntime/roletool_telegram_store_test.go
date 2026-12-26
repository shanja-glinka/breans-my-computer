package workruntime

import (
	"context"
	"errors"

	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
)

// BeginToolCall keeps a call in memTools before its program starts, as the store of a Work keeps it.
func (m *memTools) BeginToolCall(_ context.Context, call workstate.ToolCall) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.beginErr != nil {
		return 0, m.beginErr
	}
	m.calls = append(m.calls, call)
	return int64(len(m.calls)), nil
}

// EndToolCall writes the outcome of a call memTools holds as started.
func (m *memTools) EndToolCall(_ context.Context, id int64, outcome string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if id < 1 || id > int64(len(m.calls)) || m.calls[id-1].Outcome != workstate.ToolStarted {
		return errors.New("the call was not begun")
	}
	m.calls[id-1].Outcome = outcome
	return nil
}
