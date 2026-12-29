package hostworker

import (
	"context"
	"encoding/json"
	"log/slog"
	"sync"
	"time"

	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"

	ws1 "github.com/shanja-glinka/agent-threads/services/main/internal/wire/worksessionv1"
)

// ComputerVariables handles device requests locally and reports metadata without keys or values.
type ComputerVariables interface {
	Handle(context.Context, ws1.VariablesRequest) ws1.VariablesReply
	Report() (int, []ws1.Variable, error)
}

// UseVariables enables the registry only on a personal computer with protected device keys.
// It reports whether the device link can handle registry requests.
func (m *WorkSessions) UseVariables(v ComputerVariables) bool {
	if !m.computerAllowed() {
		return false
	}
	m.variables = v
	return v != nil
}

// variableRequests belongs to a single authenticated link. Cancelling one
// command never cancels the device channel or acknowledges a pending write.
type variableRequests struct {
	mu     sync.Mutex
	active map[string]context.CancelFunc
}

func (v *variableRequests) handle(ctx context.Context, m *WorkSessions, f ws1.Frame, wg *sync.WaitGroup, disconnect context.CancelFunc) {
	if m.variables == nil || f.CommandID == "" {
		return
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	id := f.CommandID
	if cancel := v.active[id]; cancel != nil {
		if f.Type == ws1.FrameVariableCancel {
			cancel()
		}
		return
	}
	if f.Type == ws1.FrameVariableCancel {
		return
	}
	var in ws1.VariablesRequest
	if len(f.Data) > 32<<10 || json.Unmarshal([]byte(f.Data), &in) != nil {
		disconnect()
		return
	}
	if v.active == nil {
		v.active = make(map[string]context.CancelFunc)
	}
	request, cancel := context.WithCancel(ctx)
	v.active[id] = cancel
	wg.Go(func() {
		defer cancel()
		reply := m.variables.Handle(request, in)
		v.mu.Lock()
		delete(v.active, id)
		v.mu.Unlock()
		raw, err := json.Marshal(reply)
		if ctx.Err() == nil && (err != nil || !m.send(ws1.Frame{Type: ws1.FrameVariables, CommandID: id, Data: string(raw)})) {
			disconnect()
		}
	})
}

// reportVariables also picks up changes made by the local CLI. Retry unchanged snapshots
// periodically so a missed report or a server restart never leaves the offline list stale.
func (m *WorkSessions) reportVariables(ctx context.Context) {
	ticker := time.NewTicker(30 * time.Second)
	defer ticker.Stop()
	previous := -1
	var next time.Time
	for {
		revision, entries, err := m.variables.Report()
		if err == nil && (revision != previous || time.Now().After(next)) {
			raw, err := json.Marshal(ws1.VariableReport{Revision: revision, Variables: entries})
			if err == nil && m.send(ws1.Frame{Type: ws1.FrameVariableReport, Data: string(raw)}) {
				previous, next = revision, time.Now().Add(5*time.Minute)
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// NewDeviceLink provides the existing signed device protocol to an installation
// without terminal support. No session runtime, launcher or shell is registered.
func NewDeviceLink(link ports.TerminalLink, home string, log *slog.Logger) *WorkSessions {
	return &WorkSessions{cfg: WorkSessionsConfig{Link: link, OwnLogin: true, ComputerHome: home, Backoff: time.Second}, log: log}
}

// RunDeviceLink reuses the authenticated transport without reporting or reconciling terminal sessions.
func (m *WorkSessions) RunDeviceLink(ctx context.Context) {
	var children sync.WaitGroup
	children.Go(func() { m.devicesLoop(ctx) })
	m.runLink(ctx)
	_ = joinWithin(runJoinBound, &children, &m.tracked)
}
