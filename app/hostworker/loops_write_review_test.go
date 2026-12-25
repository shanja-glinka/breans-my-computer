package hostworker

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"slices"
	"sync"
	"syscall"
	"testing"
	"time"

	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/loopv1"
)

func TestProtectedTurnWaitsForLostThreadWriteCompletion(t *testing.T) {
	barrier := &fakeBarrier{ttl: 1000, loseThreadCompletion: 2}
	server := guardedServer{newFakeAgentServer()}
	reports := &loopReports{by: map[string][]loopv1.InputResult{}}
	loops, _ := startProtectedLoops(t, t.TempDir(), barrier, server, reports)
	a := protectedClaim(t, "inbox-ack-lost", 7)
	sendProtectedClaim(t, loops, a, loopv1.CommandInputTools)
	eventually(t, "one turn after the original window closes", func() bool {
		return reports.last(a.HostCommandID).Status == loopv1.StatusDelivered
	})
	if history := server.history(); len(history) != 2 || server.turnCount() != 1 {
		t.Fatalf("provider wrote more than once: %v", history)
	}
	barrier.muWrite.Lock()
	writes := slices.Clone(barrier.writes)
	barrier.muWrite.Unlock()
	if len(writes) != 6 || writes[0].Operation != loopv1.WriteThreadStart || writes[0].Outcome != "" ||
		writes[4].Operation != loopv1.WriteTurnStart || writes[4].WriteNo != 2 {
		t.Fatalf("write admissions and retries: %+v", writes)
	}
	for _, w := range writes[1:4] {
		if w.Nonce != writes[0].Nonce || w.WriteNo != 1 || w.Outcome != loopv1.WriteWritten {
			t.Fatalf("thread completion changed its identity: %+v", w)
		}
	}
}

func reviewWriteJournal(t *testing.T, root string, barrier *fakeBarrier) (write loopWriteContext, args loopv1.InputArgs) {
	t.Helper()
	a := protectedClaim(t, "inbox-journal-review", 7)
	in := &loopInput{Args: a, Status: loopv1.StatusQueued, ThreadID: "previous-thread"}
	st := loopState{
		Key: a.SessionKey, ConversationID: a.ConversationID, AgentID: a.AgentID, Principal: "p",
		ThreadID: in.ThreadID, Executor: a.Manifest.Executor, Digest: a.Manifest.Digest, Inputs: map[string]*loopInput{a.Input.CommandID: in},
	}
	host := NewAssistantLoops(AssistantLoopsConfig{Root: root, Link: barrier, Log: slog.New(slog.DiscardHandler)})
	host.ctx = t.Context()
	return loopWriteContext{Context: t.Context(), loops: host, session: &loopSession{key: a.SessionKey, st: st}, input: in}, a
}

func TestProtectedRestartRestoresTheReasonOfAZeroByteRefusal(t *testing.T) {
	root := t.TempDir()
	barrier := &fakeBarrier{refusal: "stale_basis"}
	write, a := reviewWriteJournal(t, root, barrier)
	if err := os.MkdirAll(write.loops.stateDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	err := write.LoopWrite(loopv1.WriteThreadStart, 1, func(time.Time) (int, error) {
		t.Fatal("declined admission wrote bytes")
		return 0, nil
	})
	if err == nil {
		t.Fatal("write refusal disappeared")
	}
	reports := &loopReports{by: map[string][]loopv1.InputResult{}}
	server := guardedServer{newFakeAgentServer()}
	startProtectedLoops(t, root, barrier, server, reports)
	eventually(t, "durable zero-byte reason", func() bool {
		got := reports.last(a.HostCommandID)
		return got.Status == loopv1.StatusUndelivered && got.Reason == "stale_basis"
	})
}

func reviewWriteRequest(a loopv1.InputArgs, no int64) loopv1.WriteRequest {
	return loopv1.WriteRequest{
		Header: wire.V1(), SessionID: a.SessionKey, CommandID: a.Input.CommandID, HostCommandID: a.HostCommandID,
		Fence: a.Fence, Basis: a.Basis, ManifestDigest: a.Manifest.Digest, Operation: loopv1.WriteThreadStart,
		WriteNo: no, Nonce: "original-nonce", Outcome: loopv1.WriteNotWritten,
	}
}

func TestProtectedRestoreQuarantinesInvalidWriteIdentity(t *testing.T) {
	for _, test := range []struct {
		name string
		edit func(*loopv1.WriteRequest)
	}{
		{"wrong position", func(r *loopv1.WriteRequest) { r.WriteNo = 2 }},
		{"different inbox", func(r *loopv1.WriteRequest) { r.HostCommandID = "another-host-command" }},
		{"different basis", func(r *loopv1.WriteRequest) { r.Basis = &loopv1.Basis{BindingGeneration: 45} }},
	} {
		t.Run(test.name, func(t *testing.T) {
			root := t.TempDir()
			barrier := &fakeBarrier{}
			write, a := reviewWriteJournal(t, root, barrier)
			if err := os.MkdirAll(write.loops.stateDir(), 0o700); err != nil {
				t.Fatal(err)
			}
			req := reviewWriteRequest(a, 1)
			test.edit(&req)
			write.input.Given = true
			write.input.Writes = []loopWrite{{Request: req}}
			if err := write.loops.save(write.session); err != nil {
				t.Fatal(err)
			}
			reports := &loopReports{by: map[string][]loopv1.InputResult{}}
			startProtectedLoops(t, root, barrier, guardedServer{newFakeAgentServer()}, reports)
			eventually(t, "quarantined journal", func() bool {
				got := reports.last(a.HostCommandID)
				return got.Status == loopv1.StatusOutcomeUnknown && got.Reason == "invalid_write_journal"
			})
			barrier.muWrite.Lock()
			defer barrier.muWrite.Unlock()
			if len(barrier.writes) != 0 {
				t.Fatalf("invalid record was replayed: %+v", barrier.writes)
			}
		})
	}
}

func TestProtectedACKCannotSelectAWriteByNumberAlone(t *testing.T) {
	barrier := &fakeBarrier{completionRefusal: "write_not_found"}
	write, a := reviewWriteJournal(t, t.TempDir(), barrier)
	if err := os.MkdirAll(write.loops.stateDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	req := reviewWriteRequest(a, 1)
	write.input.Writes = []loopWrite{{Request: req}}
	for _, candidate := range []loopv1.WriteRequest{
		reviewWriteRequest(a, 2),
		func() loopv1.WriteRequest { altered := req; altered.Nonce = "other-nonce"; return altered }(),
	} {
		write.loops.reportWrite(t.Context(), barrier, write.session, write.input, candidate)
		if write.input.Writes[0].Acked {
			t.Fatalf("ACK of %+v changed the original write", candidate)
		}
	}
}

func TestProtectedPipeDeadlineKeepsTheMonotonicAdmissionClock(t *testing.T) {
	start := time.Now()
	inputExpiry := start.Add(1500 * time.Millisecond).Round(0)
	callerExpiry := start.Add(1700 * time.Millisecond).Round(0)
	if got := loopPipeDeadline(start, 2*time.Second, inputExpiry, callerExpiry); got != start.Add(1500*time.Millisecond) {
		t.Fatalf("input expiry lost the monotonic clock: %v", got)
	}
	if got := loopPipeDeadline(start, time.Second, inputExpiry, callerExpiry); got != start.Add(time.Second) {
		t.Fatalf("lease TTL lost the monotonic clock: %v", got)
	}
}

func TestProtectedRecoveryCanRollBackFsyncWhileReportsRun(t *testing.T) {
	barrier := &fakeBarrier{}
	write, a := reviewWriteJournal(t, t.TempDir(), barrier)
	s := write.session
	loops := write.loops
	loops.cfg.Report = func(context.Context, string, ports.HostCommandUpdate) error { return errors.New("offline") }
	s.st.ThreadID = ""
	write.input.Given, write.input.Check = true, true
	write.input.Writes = []loopWrite{{Request: reviewWriteRequest(a, 1)}}
	if err := os.MkdirAll(loops.stateDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	loops.syncState = func(*os.File) error { return syscall.EIO }
	failed := make(chan bool, 1)
	var wg sync.WaitGroup
	wg.Go(func() {
		for range 100 {
			if !loops.recoverProtected(t.Context(), s) {
				failed <- false
				return
			}
		}
		failed <- true
	})
	wg.Go(func() {
		for range 100 {
			loops.report(s, a.Input.CommandID)
			loops.replayWrites(t.Context(), s)
		}
	})
	wg.Wait()
	if !<-failed || !write.input.Check || write.input.Status != loopv1.StatusQueued || write.input.Writes[0].Acked {
		t.Fatalf("failed fsync changed the recoverable input: %+v", write.input)
	}
}
