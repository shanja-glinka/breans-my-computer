package hostworker

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
	"testing"

	orch "github.com/shanja-glinka/agent-threads/services/main/internal/domain/orchestration"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
)

// blockingSource answers the snapshot; on its blockAt-th call it blocks until gate closes or its context ends.
type blockingSource struct {
	mu      sync.Mutex
	profile ports.WorkSessionProfile
	calls   int
	blockAt int
	entered chan struct{}
	gate    chan struct{}
}

func (s *blockingSource) WorkSessionProfile(ctx context.Context, _ string, _ orch.WorkerProfileRef) (ports.WorkSessionProfile, error) {
	s.mu.Lock()
	s.calls++
	n := s.calls
	s.mu.Unlock()
	if n == s.blockAt {
		close(s.entered)
		select {
		case <-s.gate:
		case <-ctx.Done():
			return ports.WorkSessionProfile{}, ctx.Err()
		}
	}
	return s.profile, nil
}

// reloadKey reads the state file of the test key back, as a restarted host would.
func reloadKey(t *testing.T, m *WorkSessions) keyState {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(m.keysDir(), extKey+".json"))
	if err != nil {
		t.Fatal(err)
	}
	var k keyState
	if err := json.Unmarshal(raw, &k); err != nil {
		t.Fatal(err)
	}
	return k
}

// TestRelaunchRecoveryOutlivesTheReportContext: the routes of a relaunched agent are reinstalled on the host's lifetime context. A
// report context that is cancelled mid-recovery (a terminal link that drops) does not end it: the routes come back.
func TestRelaunchRecoveryOutlivesTheReportContext(t *testing.T) {
	t.Parallel()
	h, ref, snap := extFixture(t)
	src := &blockingSource{profile: snap, blockAt: 2, entered: make(chan struct{}), gate: make(chan struct{})}
	m := newExtSessionsFrom(t, h, src)
	m.mu.Lock()
	m.life = t.Context()
	m.mu.Unlock()
	startExtSession(t, m, ref)
	session := h.tools.last()
	h.rt.setShell(extKey)
	m.reconcileVanishedAsync(t.Context(), m.rememberedKeys())
	setAgentPhase(h.rt, extKey)
	reportCtx, cancel := context.WithCancel(t.Context())
	m.reconcileVanishedAsync(reportCtx, m.rememberedKeys())
	<-src.entered
	cancel()
	close(src.gate)
	m.recoveries.Wait()
	if _, closes, _, installs := session.state(); installs != 2 || closes != 0 {
		t.Fatalf("the report context ended the relaunch recovery: installs=%d closes=%d, want the routes back", installs, closes)
	}
}

// TestLateStateWriteKeepsTheMark: a state save that comes after a mark writes the marked state, and the file reloads with the mark.
func TestLateStateWriteKeepsTheMark(t *testing.T) {
	t.Parallel()
	h, ref, snap := extFixture(t)
	m := newExtSessions(t, h, &extSource{profile: snap}, nil)
	startExtSession(t, m, ref)
	gen := sessionState(m, extKey)
	m.markExternalUnavailable(t.Context(), extKey, sessionTransport(m, extKey), gen)
	m.saveKey(gen)
	if !reloadKey(t, m).ExternalUnavailable {
		t.Fatal("a late state save reloaded without the mark")
	}
}

// TestStateWritesRacingTheMarkKeepIt: a state save racing a mark, many times over, never reloads without the mark: each write is
// made from the state current under the lock that orders the file.
func TestStateWritesRacingTheMarkKeepIt(t *testing.T) {
	t.Parallel()
	for i := range 60 {
		h, ref, snap := extFixture(t)
		m := newExtSessions(t, h, &extSource{profile: snap}, nil)
		startExtSession(t, m, ref)
		gen, transport := sessionState(m, extKey), sessionTransport(m, extKey)
		done := make(chan struct{})
		go func() {
			defer close(done)
			m.saveKey(gen)
		}()
		m.markExternalUnavailable(t.Context(), extKey, transport, gen)
		<-done
		if !reloadKey(t, m).ExternalUnavailable {
			t.Fatalf("iteration %d: a state save racing the mark reloaded without it", i)
		}
	}
}
