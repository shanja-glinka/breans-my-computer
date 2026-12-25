package hostworker

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"reflect"
	"testing"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workleasev1"
)

type memoryLocalJournal struct {
	raw json.RawMessage
}

func (j *memoryLocalJournal) LoadLocalWork(context.Context) (json.RawMessage, error) {
	return bytes.Clone(j.raw), nil
}

func (j *memoryLocalJournal) SaveLocalWork(_ context.Context, raw json.RawMessage) error {
	j.raw = bytes.Clone(raw)
	return nil
}

// The recorded messages of the protocol that both sides check.
const (
	leaseMessages = "../../shared/internal/wire/workleasev1/testdata/lease_control_v1.json"
	localMessages = "../../shared/internal/wire/workleasev1/testdata/local_work_v1.json"
)

func workLocalFixture[T any](t *testing.T, filename, name string) T {
	t.Helper()
	raw, err := os.ReadFile(filename)
	if err != nil {
		t.Fatal(err)
	}
	var cases []struct {
		Name string
		Body json.RawMessage
	}
	if err := json.Unmarshal(raw, &cases); err != nil {
		t.Fatal(err)
	}
	for _, c := range cases {
		if c.Name == name {
			var out T
			if err := json.Unmarshal(c.Body, &out); err != nil {
				t.Fatal(err)
			}
			return out
		}
	}
	t.Fatalf("missing fixture %s", name)
	var zero T
	return zero
}

func newLocalWorkFixture(t *testing.T) (*LocalWorkLedger, *memoryLocalJournal, workleasev1.StartRequest, *time.Time) {
	t.Helper()
	start := workLocalFixture[workleasev1.StartRequest](t, localMessages, "Start with cap and slot hint")
	query := workLocalFixture[workleasev1.SyncRequest](t, leaseMessages, "sync issue")
	reply := workLocalFixture[workleasev1.SyncResponse](t, leaseMessages, "issue exact reply")
	now := reply.Results[0].Lease.IssuedAt
	journal := &memoryLocalJournal{}
	broker, err := NewLocalWorkLedger(t.Context(), journal, query.Host, func() time.Time { return now })
	if err != nil {
		t.Fatal(err)
	}
	verify := func(result workleasev1.SyncResult) error {
		if result.Lease == nil || result.Lease.Proof != "fixture-core-lease-attestation" || result.FreshnessProof != "fixture-window-1" {
			return errLocalStale
		}
		return nil
	}
	if err := broker.ApplyLease(query, reply, "slot-1", now, verify); err != nil {
		t.Fatal(err)
	}
	return broker, journal, start, &now
}

func TestLocalWorkStopAndCancelTombstonesSurviveRestart(t *testing.T) {
	b, journal, start, now := newLocalWorkFixture(t)
	ctx := t.Context()
	cancel := workLocalFixture[workleasev1.CancelRequest](t, localMessages, "Cancel")
	result, err := b.BeginCancel(ctx, cancel)
	if err != nil || !result.Matches(cancel) || result.Stage != workleasev1.StoppedBeforeStart {
		t.Fatalf("cancel before Start: %+v, %v", result, err)
	}
	b, err = NewLocalWorkLedger(ctx, journal, b.host, func() time.Time { return *now })
	if err != nil {
		t.Fatal(err)
	}
	state, err := b.Accept(ctx, start)
	if err != nil || state.Version != result.Version || state.Terminal.EndState != workleasev1.NotStarted {
		t.Fatalf("late Start after restart: %+v, %v", state, err)
	}
	start.ExecutionRequestID, err = workleasev1.ExecutionID(start.Scope.WorkID, start.Scope.RouteEpoch, workleasev1.RouteLocal, 2)
	if err != nil {
		t.Fatal(err)
	}
	fence := workleasev1.Close{
		Header: wire.V1(), OperationID: "stop-work", Scope: start.Scope, Host: b.host,
		Policy: workleasev1.StopPolicy, NewGeneration: 1, CloseMode: workleasev1.ProcessClosed,
	}
	ack, err := b.CloseWriter(ctx, fence, nil)
	if err != nil || !ack.Matches(fence) {
		t.Fatalf("stop fence before second Start: %+v, %v", ack, err)
	}
	state, err = b.Accept(ctx, start)
	if err != nil || state.Stage != workleasev1.StoppedBeforeStart {
		t.Fatalf("late Start crossed Stop: %+v, %v", state, err)
	}
}

func TestLocalWorkCloseRequiresWriterAndAcceptsOnlyExactReportACK(t *testing.T) {
	b, journal, start, now := newLocalWorkFixture(t)
	ctx := t.Context()
	if _, err := b.Accept(ctx, start); err != nil {
		t.Fatal(err)
	}
	req := workleasev1.StatusRequest{Header: wire.V1(), Attempt: start.Attempt}
	if _, err := b.BeginWrite(ctx, req, 1, time.Time{}); err != nil {
		t.Fatal(err)
	}
	closed := workleasev1.Close{
		Header: wire.V1(), OperationID: "policy-disable", Scope: start.Scope, Host: b.host,
		Policy: workleasev1.AgentPolicy, PolicySubjectID: start.Participant.AgentID, OldGeneration: 9, NewGeneration: 10,
		CloseMode: workleasev1.NewInputClosed,
	}
	if _, err := b.CloseWriter(ctx, closed, nil); !errors.Is(err, errLocalUncertain) {
		t.Fatalf("intent got close ACK without writer: %v", err)
	}
	ack, err := b.CloseWriter(ctx, closed, func(_ context.Context, f workleasev1.Close, pending []workleasev1.LocalState) ([]string, error) {
		if f != closed || len(pending) != 1 || pending[0].ExecutionRequestID != req.ExecutionRequestID {
			t.Fatalf("wrong physical closure: %+v, %+v", f, pending)
		}
		return []string{"writer-a"}, nil
	})
	if err != nil || !ack.Matches(closed) {
		t.Fatalf("physical close: %+v, %v", ack, err)
	}
	if replay, err := b.CloseWriter(ctx, closed, nil); err != nil || !reflect.DeepEqual(replay, ack) {
		t.Fatalf("exact replay: %+v, %v", replay, err)
	}
	terminal := workleasev1.LocalTerminalV1{
		Header: wire.V1(), ExecutionRequestID: req.ExecutionRequestID, ReportRevision: 1,
		EndState: workleasev1.OutcomeUnknown, ObservedUsage: &workleasev1.Usage{},
	}
	if err := b.RecordTerminal(ctx, req, terminal); err != nil {
		t.Fatal(err)
	}
	b, err = NewLocalWorkLedger(ctx, journal, b.host, func() time.Time { return *now })
	if err != nil {
		t.Fatal(err)
	}
	reports := b.PendingReports(b.host)
	if len(reports) != 1 || reports[0].Terminal.EndState != workleasev1.OutcomeUnknown {
		t.Fatalf("restart lost uncertain usage: %+v", reports)
	}
	batch := workleasev1.SettleRequest{Header: wire.V1(), OperationID: "settle", Host: b.host, Reports: reports, Closes: []workleasev1.LeaseClose{}}
	receipt := workleasev1.ReportAck{LeaseID: start.LeaseID, ExecutionRequestID: req.ExecutionRequestID, ReportRevision: 1, Digest: reports[0].Digest}
	out := workleasev1.SettleResponse{
		Header: wire.V1(), OperationID: batch.OperationID, Host: batch.Host,
		Reports: []workleasev1.ReportAck{receipt}, Closes: []workleasev1.LeaseCloseAck{},
	}
	out.Reports[0].ReportRevision++
	if err := b.AckReports(ctx, batch, out); err == nil || len(b.PendingReports(b.host)) != 1 {
		t.Fatalf("foreign ACK consumed the report: %v", err)
	}
	out.Reports[0] = receipt
	if err := b.AckReports(ctx, batch, out); err != nil || len(b.PendingReports(b.host)) != 0 {
		t.Fatalf("exact ACK did not consume the report: %v", err)
	}
	if _, err := b.BeginWrite(ctx, req, 2, time.Time{}); !errors.Is(err, errLocalStale) {
		t.Fatalf("intent replay began another write: %v", err)
	}
}

func TestLocalWorkFreshnessExpiresBeforeStartIntent(t *testing.T) {
	b, _, start, now := newLocalWorkFixture(t)
	if _, err := b.Accept(t.Context(), start); err != nil {
		t.Fatal(err)
	}
	*now = now.Add(workleasev1.MaxFreshness)
	req := workleasev1.StatusRequest{Header: wire.V1(), Attempt: start.Attempt}
	if _, err := b.BeginWrite(t.Context(), req, 1, time.Time{}); !errors.Is(err, errLocalStale) {
		t.Fatalf("expired freshness acquired writer: %v", err)
	}
}

func TestLocalWriteGateKeepsToolReplyOpenAfterJoiningTheInputWriter(t *testing.T) {
	gate := NewLocalWriteGate()
	ctx := t.Context()
	deadline := time.Now().Add(time.Minute)
	entered, release, done := make(chan struct{}), make(chan struct{}), make(chan error, 1)
	go func() {
		_, err := gate.Run(ctx, false, deadline, 1, func(time.Time) (int, error) {
			close(entered)
			<-release
			return 1, nil
		})
		done <- err
	}()
	<-entered
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if err := gate.Close(cancelled, false, nil); !errors.Is(err, context.Canceled) {
		t.Fatalf("close claimed a physically active writer: %v", err)
	}
	close(release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if err := gate.Close(ctx, false, nil); err != nil {
		t.Fatal(err)
	}
	write := func(time.Time) (int, error) { return 1, nil }
	if _, err := gate.Run(ctx, false, deadline, 1, write); !errors.Is(err, errLocalStale) {
		t.Fatalf("closed input wrote again: %v", err)
	}
	if _, err := gate.Run(ctx, true, deadline, 1, write); err != nil {
		t.Fatalf("authorized reply could not finish: %v", err)
	}
	if _, err := gate.Run(ctx, true, deadline, 2, write); !errors.Is(err, io.ErrShortWrite) {
		t.Fatalf("partial reply lost its error: %v", err)
	}
	if _, err := gate.Run(ctx, true, deadline, 1, write); !errors.Is(err, errLocalStale) {
		t.Fatalf("partial frame reused writer: %v", err)
	}
}
