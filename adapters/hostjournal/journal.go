// Package hostjournal implements the host's local durable dispatch/receipt spool.
package hostjournal

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"syscall"
	"time"

	orch "github.com/shanja-glinka/agent-threads/services/main/internal/domain/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/platform/telemetry"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/loopv1"
)

var _ ports.TurnProofJournal = (*Journal)(nil)

type entry struct {
	Receipt  orch.Receipt `json:"receipt"`
	Digest   string       `json:"digest"`
	Accepted bool         `json:"accepted"`
}
type record struct {
	AttemptID string  `json:"attemptId"`
	Fence     int64   `json:"fence"`
	Started   bool    `json:"started"`
	Entries   []entry `json:"entries"`
	// TurnScheme is "v1" once the launcher command of the attempt's model run is assembled under
	// [orch.LauncherTurn]; a record without it (an older host, an instrumental task, a lost
	// journal) is never proven. Principal is the principal whose login folder the run used.
	TurnScheme string `json:"turnScheme,omitempty"`
	Principal  string `json:"principal,omitempty"`
	// ProofSeq, when set, is the sequence number of the interrupted-dispatch receipt that closed
	// a provable record: the proof of its turn is still owed ("proof pending").
	ProofSeq int `json:"proofSeq,omitempty"`
	// Trace is the valid W3C parent of the attempt's request, taken when the attempt begins; empty when none (IMPL-083 F20). Recover and
	// TurnGone name it in the receipts they add, and an older record without it reads as no parent.
	Trace string `json:"trace,omitempty"`
}

// Journal owns its directory exclusively until Close. Payloads are retained
// only while delivery is pending; accepted entries keep identity tombstones.
type Journal struct {
	mu   sync.Mutex
	root *os.Root
	lock *os.File
	// recovered is set by Recover: from then on the worker serves, and a record without the
	// interrupted-dispatch receipt may belong to an attempt running in this process.
	recovered bool
}

// New opens a private directory and obtains a process-exclusive lock. A second
// worker using the same state root fails before registration or execution.
func New(root string) (*Journal, error) {
	if root == "" {
		return nil, errors.New("empty receipt journal path")
	}
	if err := os.MkdirAll(root, 0o700); err != nil {
		return nil, err
	}
	dirRoot, err := os.OpenRoot(root)
	if err != nil {
		return nil, err
	}
	if err = dirRoot.Chmod(".", 0o700); err != nil {
		return nil, errors.Join(err, dirRoot.Close())
	}
	f, err := dirRoot.OpenFile(".lock", os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return nil, errors.Join(err, dirRoot.Close())
	}
	if err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return nil, errors.Join(fmt.Errorf("receipt journal already owned: %w", err), f.Close(), dirRoot.Close())
	}
	// Sync the new directory entry and contents before relying on the journal.
	parent, err := os.OpenRoot(filepath.Dir(root))
	if err != nil {
		return nil, errors.Join(err, f.Close(), dirRoot.Close())
	}
	err = errors.Join(syncDirectory(dirRoot), syncDirectory(parent), parent.Close())
	if err != nil {
		return nil, errors.Join(err, f.Close(), dirRoot.Close())
	}

	return &Journal{root: dirRoot, lock: f}, nil
}

// Close releases the worker ownership lock.
func (j *Journal) Close() error {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.lock == nil {
		return nil
	}
	err := errors.Join(j.lock.Close(), j.root.Close())
	j.lock = nil
	return err
}

func key(id string, fence int64) string {
	h := sha256.Sum256([]byte(fmt.Sprintf("%s\x00%d", id, fence)))
	return hex.EncodeToString(h[:]) + ".json"
}

func (j *Journal) read(id string, fence int64) (record, bool, error) {
	raw, err := j.root.ReadFile(key(id, fence))
	if errors.Is(err, os.ErrNotExist) {
		return record{AttemptID: id, Fence: fence}, false, nil
	}
	if err != nil {
		return record{}, false, err
	}
	var r record
	if err := json.Unmarshal(raw, &r); err != nil {
		return record{}, false, err
	}
	if r.AttemptID != id || r.Fence != fence {
		return record{}, false, errors.New("journal identity mismatch")
	}
	return r, true, nil
}

func (j *Journal) save(r record) error {
	raw, err := json.Marshal(r)
	if err != nil {
		return err
	}
	return j.saveFile(key(r.AttemptID, r.Fence), raw)
}

func (j *Journal) saveFile(destination string, raw []byte) error {
	name := ".pending-" + rand.Text()
	f, err := j.root.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer func() { _ = j.root.Remove(name) }() // The temp name disappears on successful rename.
	if err = f.Chmod(0o600); err == nil {
		_, err = f.Write(raw)
	}
	if err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	if err := j.root.Rename(name, destination); err != nil {
		return err
	}
	return syncDirectory(j.root)
}

func syncDirectory(root *os.Root) error {
	dir, err := root.Open(".")
	if err != nil {
		return err
	}
	return errors.Join(dir.Sync(), dir.Close())
}

func (j *Journal) ready(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if j.lock == nil {
		return errors.New("receipt journal closed")
	}
	return nil
}

// Begin durably excludes any second execution, including after a restart.
func (j *Journal) Begin(ctx context.Context, id string, fence int64) (bool, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if err := j.ready(ctx); err != nil {
		return false, err
	}
	if id == "" || fence <= 0 {
		return false, errors.New("invalid execution identity")
	}
	r, exists, err := j.read(id, fence)
	if err != nil || exists {
		return false, err
	}
	r.Trace = telemetry.Traceparent(ctx)
	if err := j.save(r); err != nil {
		return false, err
	}
	return true, nil
}

// Dispatch persists the possible-send boundary before the acknowledgement.
func (j *Journal) Dispatch(ctx context.Context, id string, fence int64) error {
	j.mu.Lock()
	defer j.mu.Unlock()
	if err := j.ready(ctx); err != nil {
		return err
	}
	r, exists, err := j.read(id, fence)
	if err != nil {
		return err
	}
	if !exists {
		return orch.ErrNotFound
	}
	for _, e := range r.Entries {
		if terminal(e.Receipt.Kind) {
			return orch.ErrStaleFence
		}
	}
	r.Started = true
	return j.save(r)
}

// MarkTurn records that the launcher command of the attempt's model run is assembled under
// [orch.LauncherTurn] and names the principal whose login folder it uses. It is written
// after the dispatch marker and before the process is spawned, so a restart finds a record
// of a unit that may exist. Repeating it with the same principal changes nothing. It returns
// [orch.ErrNotFound] for an attempt the journal has no record of, an error when the record
// has no dispatch marker yet (the order is part of the contract), and [orch.ErrStaleFence] for a
// record that already has a final receipt: that record is left as it is and never becomes provable.
func (j *Journal) MarkTurn(ctx context.Context, id string, fence int64, principalID string) error {
	j.mu.Lock()
	defer j.mu.Unlock()
	if err := j.ready(ctx); err != nil {
		return err
	}
	r, exists, err := j.read(id, fence)
	if err != nil {
		return err
	}
	if !exists {
		return orch.ErrNotFound
	}
	if !r.Started {
		return errors.New("turn marked before the dispatch marker")
	}
	for _, e := range r.Entries {
		if terminal(e.Receipt.Kind) {
			return orch.ErrStaleFence
		}
	}
	r.TurnScheme, r.Principal = orch.TurnSchemeV1, principalID
	return j.save(r)
}

// provable reports whether the host may prove the end of the record's turn: the model run was
// assembled under the v1 scheme, was started, and has no final receipt, apart from the
// interrupted-dispatch one that the proof is still owed behind.
func provable(r record) bool {
	if r.TurnScheme != orch.TurnSchemeV1 || !r.Started {
		return false
	}
	for _, e := range r.Entries {
		if terminal(e.Receipt.Kind) && (r.ProofSeq == 0 || e.Receipt.Seq != r.ProofSeq) {
			return false
		}
	}
	return true
}

// provableNow is [provable] for a journal in its current phase. Before Recover nothing runs in
// this process, so a record without a final receipt belongs to a dead attempt; after it, only
// a record that Recover closed as interrupted does, since any other may be running right now.
func (j *Journal) provableNow(r record) bool {
	return provable(r) && (!j.recovered || r.ProofSeq > 0)
}

// ProvableTurns lists the records whose turn the host may prove, in a fixed order. A record
// with a final receipt (a result or an error the process itself delivered) is never listed:
// that receipt is delivered instead. After Recover only the records it closed as
// interrupted are listed, never an attempt that may be running in this process.
func (j *Journal) ProvableTurns(ctx context.Context) ([]ports.ProvableTurn, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if err := j.ready(ctx); err != nil {
		return nil, err
	}
	records, err := j.records()
	if err != nil {
		return nil, err
	}
	var out []ports.ProvableTurn
	for _, r := range records {
		if j.provableNow(r) {
			out = append(out, ports.ProvableTurn{AttemptID: r.AttemptID, Fence: r.Fence, PrincipalID: r.Principal, Turn: orch.LauncherTurn(r.AttemptID, r.Fence)})
		}
	}
	sort.Slice(out, func(i, k int) bool {
		if out[i].AttemptID != out[k].AttemptID {
			return out[i].AttemptID < out[k].AttemptID
		}
		return out[i].Fence < out[k].Fence
	})
	return out, nil
}

// TurnGone adds the `process_gone` error receipt, the next sequence number of the attempt,
// as the proof that its turn ended without delivering a result. It re-checks the record under
// the journal's lock: a final receipt that appeared meanwhile, or an attempt that may be running
// in this process, is [ports.ErrTurnNotProvable].
func (j *Journal) TurnGone(ctx context.Context, id string, fence int64) error {
	return j.turnGone(ctx, id, fence, loopv1.ComputerJobRunReport{})
}

// TurnGoneAfter is [Journal.TurnGone] of a turn whose CLI is known to have worked for ran before the program stopped (D-238).
func (j *Journal) TurnGoneAfter(ctx context.Context, id string, fence int64, ran time.Duration) error {
	ms := ran.Milliseconds()
	return j.turnGone(ctx, id, fence, loopv1.ComputerJobRunReport{RanMS: &ms})
}

func (j *Journal) turnGone(ctx context.Context, id string, fence int64, run loopv1.ComputerJobRunReport) error {
	body, err := json.Marshal(struct {
		Code    string `json:"code"`
		Message string `json:"message"`
		loopv1.ComputerJobRunReport
	}{"process_gone", "the turn ended without a result after a host restart", run})
	if err != nil {
		return err
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	if err := j.ready(ctx); err != nil {
		return err
	}
	r, exists, err := j.read(id, fence)
	if err != nil {
		return err
	}
	if !exists {
		return orch.ErrNotFound
	}
	if !j.provableNow(r) {
		return ports.ErrTurnNotProvable
	}
	seq := 0
	for _, e := range r.Entries {
		seq = max(seq, e.Receipt.Seq)
	}
	receipt := orch.Receipt{AttemptID: id, Fence: fence, Kind: orch.ReceiptError, Seq: seq + 1, Body: body, Trace: r.Trace}
	r.Entries = append(r.Entries, entry{Receipt: receipt, Digest: digest(receipt)})
	r.ProofSeq = 0
	return j.save(r)
}

func digest(r orch.Receipt) string { h := sha256.Sum256(r.Body); return hex.EncodeToString(h[:]) }
func same(a, b orch.Receipt) bool {
	return a.AttemptID == b.AttemptID && a.Fence == b.Fence && a.Kind == b.Kind && a.Seq == b.Seq
}

func terminal(k orch.ReceiptKind) bool {
	return k == orch.ReceiptResult || k == orch.ReceiptError || k == orch.ReceiptCancelled || k == orch.ReceiptNoSend
}

// Put commits the receipt before any network delivery. A conflicting retry is rejected.
func (j *Journal) Put(ctx context.Context, receipt orch.Receipt) error {
	j.mu.Lock()
	defer j.mu.Unlock()
	if err := j.ready(ctx); err != nil {
		return err
	}
	if receipt.AttemptID == "" || receipt.Fence <= 0 || receipt.Seq <= 0 || !receipt.Kind.Valid() || !json.Valid(receipt.Body) {
		return errors.New("invalid journal receipt")
	}
	r, _, err := j.read(receipt.AttemptID, receipt.Fence)
	if err != nil {
		return err
	}
	for _, e := range r.Entries {
		if same(e.Receipt, receipt) {
			if e.Digest != digest(receipt) {
				return orch.ErrIdempotencyConflict
			}
			return nil
		}
	}
	receipt.Body = bytes.Clone(receipt.Body)
	r.Entries = append(r.Entries, entry{Receipt: receipt, Digest: digest(receipt)})
	return j.save(r)
}

func (j *Journal) records() ([]record, error) {
	files, err := fs.ReadDir(j.root.FS(), ".")
	if err != nil {
		return nil, err
	}
	var records []record
	for _, f := range files {
		if filepath.Ext(f.Name()) != ".json" {
			continue
		}
		raw, err := j.root.ReadFile(f.Name())
		if err != nil {
			return nil, err
		}
		var r record
		if err := json.Unmarshal(raw, &r); err != nil {
			return nil, err
		}
		if key(r.AttemptID, r.Fence) != f.Name() {
			return nil, errors.New("journal identity mismatch")
		}
		records = append(records, r)
	}
	return records, nil
}

// Recover converts each interrupted dispatch into an explicit possible-send
// error. It never reconstructs a provider turn from the journal.
//
// Two side effects serve the proof of the turn's end (IMPL-059 B7). A started record of the v1
// turn scheme gets its dispatch_interrupted receipt's sequence number as ProofSeq, the mark that
// the proof of its end is still owed behind that receipt. And once Recover has returned the
// journal is in its recovered phase: [Journal.ProvableTurns] and [Journal.TurnGone] then accept
// only such marked records, since any other record without a final receipt may belong to an
// attempt that is running in this process. Proofs taken before Recover see every unfinished
// v1 record; the startup stage therefore proves first.
func (j *Journal) Recover(ctx context.Context) error {
	j.mu.Lock()
	defer j.mu.Unlock()
	if err := j.ready(ctx); err != nil {
		return err
	}
	records, err := j.records()
	if err != nil {
		return err
	}
	for _, r := range records {
		sealed := false
		seq := 0
		for _, e := range r.Entries {
			sealed = sealed || terminal(e.Receipt.Kind)
			seq = max(seq, e.Receipt.Seq)
		}
		if sealed {
			continue
		}
		receipt := orch.Receipt{AttemptID: r.AttemptID, Fence: r.Fence, Kind: orch.ReceiptError, Seq: seq + 1, Body: []byte(`{"code":"dispatch_interrupted","message":"provider outcome unknown after host restart"}`), Trace: r.Trace}
		if !r.Started {
			receipt.Kind = orch.ReceiptNoSend
			receipt.Body = []byte(`{"code":"preparation_interrupted","noSend":true}`)
		} else if r.TurnScheme == orch.TurnSchemeV1 {
			// The turn's end is still owed: the host repeats the proof and then adds process_gone.
			r.ProofSeq = receipt.Seq
		}
		r.Entries = append(r.Entries, entry{Receipt: receipt, Digest: digest(receipt)})
		if err := j.save(r); err != nil {
			return err
		}
	}
	j.recovered = true
	return nil
}

// Pending returns deterministic delivery order, preserving usage before results.
func (j *Journal) Pending(ctx context.Context) ([]orch.Receipt, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if err := j.ready(ctx); err != nil {
		return nil, err
	}
	records, err := j.records()
	if err != nil {
		return nil, err
	}
	var out []orch.Receipt
	for _, r := range records {
		for _, e := range r.Entries {
			if !e.Accepted {
				receipt := e.Receipt
				receipt.Body = bytes.Clone(receipt.Body)
				out = append(out, receipt)
			}
		}
	}
	sort.Slice(out, func(i, k int) bool {
		if out[i].AttemptID != out[k].AttemptID {
			return out[i].AttemptID < out[k].AttemptID
		}
		if out[i].Fence != out[k].Fence {
			return out[i].Fence < out[k].Fence
		}
		return out[i].Seq < out[k].Seq
	})
	return out, nil
}

// Ack drops content only after durable remote acceptance or authenticated stale fence.
func (j *Journal) Ack(ctx context.Context, receipt orch.Receipt) error {
	j.mu.Lock()
	defer j.mu.Unlock()
	if err := j.ready(ctx); err != nil {
		return err
	}
	r, _, err := j.read(receipt.AttemptID, receipt.Fence)
	if err != nil {
		return err
	}
	for i, e := range r.Entries {
		if same(e.Receipt, receipt) {
			if e.Digest != digest(receipt) {
				return orch.ErrIdempotencyConflict
			}
			r.Entries[i].Accepted = true
			r.Entries[i].Receipt.Body = nil
			return j.save(r)
		}
	}
	return orch.ErrNotFound
}
