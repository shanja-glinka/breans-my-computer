package hostworker

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"

	"github.com/google/uuid"

	orch "github.com/shanja-glinka/agent-threads/services/main/internal/domain/orchestration"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/transferv1"
)

// transferLauncherFake is the launcher of one host: an export writes "archive of <ref>", an import reads the archive
// back and reports its digest, and every call is counted.
type transferLauncherFake struct {
	mu           sync.Mutex
	exports      int
	imports      int
	removes      int
	denied       []string
	maxBytes     int64
	exportErr    error
	importErr    error
	removeErr    error
	removeAbsent bool
}

func (f *transferLauncherFake) Export(_ context.Context, _, ref, outFile string, deny []string, maxBytes int64) (LauncherExport, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.exports++
	f.denied, f.maxBytes = deny, maxBytes
	if f.exportErr != nil {
		return LauncherExport{}, f.exportErr
	}
	content := archiveOf(ref)
	if err := os.WriteFile(outFile, content, 0o600); err != nil {
		return LauncherExport{}, err
	}
	return LauncherExport{Archive: int64(len(content)), SHA256: digestOf(content)}, nil
}

func (f *transferLauncherFake) Import(_ context.Context, _, _, inFile string, _ int64) (LauncherImport, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.imports++
	if f.importErr != nil {
		return LauncherImport{}, f.importErr
	}
	raw, err := os.ReadFile(inFile)
	if err != nil {
		return LauncherImport{}, err
	}
	return LauncherImport{SHA256: digestOf(raw)}, nil
}

func (f *transferLauncherFake) Remove(context.Context, string, string) (LauncherRemove, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.removes++
	if f.removeErr != nil {
		return LauncherRemove{}, f.removeErr
	}
	return LauncherRemove{Absent: f.removeAbsent}, nil
}

// transferArchivesFake is the Orchestrator's archive store. loseAck makes that many uploads store the archive and then
// fail, as a lost acknowledgement does.
type transferArchivesFake struct {
	mu        sync.Mutex
	stored    map[string][]byte
	uploads   int
	downloads int
	loseAck   int
}

func (a *transferArchivesFake) UploadArchive(_ context.Context, _, itemID, _ string, _ int64, file string) (ArchiveReceipt, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.uploads++
	raw, err := os.ReadFile(file)
	if err != nil {
		return ArchiveReceipt{}, err
	}
	a.stored[itemID] = raw
	if a.loseAck > 0 {
		a.loseAck--
		return ArchiveReceipt{}, errors.New("connection reset")
	}
	return ArchiveReceipt{Size: int64(len(raw)), SHA256: digestOf(raw)}, nil
}

func (a *transferArchivesFake) DownloadArchive(_ context.Context, _, itemID, _ string, _ int64, digest string, size int64, dest string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.downloads++
	raw, ok := a.stored[itemID]
	if !ok || digestOf(raw) != digest || int64(len(raw)) != size {
		return errors.New("archive does not match")
	}
	return os.WriteFile(dest, raw, 0o600)
}

// transferLedgerFake is the journal in memory, with one gate per session item.
type transferLedgerFake struct {
	mu      sync.Mutex
	entries map[string]TransferEntry
	gates   map[string]chan struct{}
}

func (l *transferLedgerFake) Get(_ context.Context, transfer, item, action string) (TransferEntry, bool, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	e, ok := l.entries[transfer+"/"+item+"/"+action]
	return e, ok, nil
}

func (l *transferLedgerFake) Put(_ context.Context, transfer, item, action string, e TransferEntry) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.entries[transfer+"/"+item+"/"+action] = e
	return nil
}

func (l *transferLedgerFake) Lock(ctx context.Context, kind, ref string) (func(), error) {
	key := kind + "\x00" + ref
	l.mu.Lock()
	gate, ok := l.gates[key]
	if !ok {
		gate = make(chan struct{}, 1)
		l.gates[key] = gate
	}
	l.mu.Unlock()
	select {
	case gate <- struct{}{}:
		return func() { <-gate }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// transferContractFake answers the contract probe.
type transferContractFake struct {
	ok  bool
	err error
}

func (c transferContractFake) SessionTransferContract(context.Context) (bool, error) {
	return c.ok, c.err
}

// transferFixture is a transfer worker with its fakes and a fresh state root.
type transferFixture struct {
	worker   *TransferWorker
	launcher *transferLauncherFake
	archives *transferArchivesFake
	ledger   *transferLedgerFake
	state    string
}

func newTransferFixture(t *testing.T) transferFixture {
	t.Helper()
	f := transferFixture{
		launcher: &transferLauncherFake{},
		archives: &transferArchivesFake{stored: map[string][]byte{}},
		ledger:   &transferLedgerFake{entries: map[string]TransferEntry{}, gates: map[string]chan struct{}{}},
		state:    t.TempDir(),
	}
	w, err := NewTransferWorker(TransferConfig{StateRoot: f.state, Layout: true, Launcher: f.launcher, Archives: f.archives, Ledger: f.ledger, Contract: transferContractFake{ok: true}})
	if err != nil {
		t.Fatal(err)
	}
	f.worker = w
	return f
}

// archiveOf is the archive the fake launcher writes for ref.
func archiveOf(ref string) []byte { return []byte("archive of " + ref) }

// digestOf returns the lowercase hex SHA-256 digest of raw.
func digestOf(raw []byte) string {
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

// itemFor returns the item of kind and ref with the id the Orchestrator derives for it.
func itemFor(kind, ref string, fence int64) transferItem {
	return transferItem{ItemID: transferv1.ItemID(kind, ref), Kind: kind, Ref: ref, Fence: fence, MaxBytes: 1 << 20, Deny: []string{"claude"}}
}

// runTransfer settles one command and returns its single report.
func runTransfer(t *testing.T, w *TransferWorker, kind, transfer, id string, it transferItem) ports.HostCommandUpdate {
	t.Helper()
	args, err := json.Marshal(transferArgs{V: wire.Version, TransferID: transfer, Items: []transferItem{it}})
	if err != nil {
		t.Fatal(err)
	}
	var got []ports.HostCommandUpdate
	w.Handle(context.Background(), ports.HostCommand{ID: id, Kind: kind, Args: args}, func(u ports.HostCommandUpdate) { got = append(got, u) })
	if len(got) != 1 {
		t.Fatalf("reports = %d, want 1", len(got))
	}
	return got[0]
}

// receiptItemOf decodes the single item of the receipt of a report.
func receiptItemOf(t *testing.T, u ports.HostCommandUpdate) transferReceiptItem {
	t.Helper()
	var r transferReceipt
	if err := json.Unmarshal(u.Result, &r); err != nil || len(r.Items) != 1 {
		t.Fatalf("receipt = %s (err %v)", u.Result, err)
	}
	return r.Items[0]
}

// transferDirFiles lists the archive files that remain in the transfer folder.
func transferDirFiles(t *testing.T, state, transfer string) []string {
	t.Helper()
	entries, err := os.ReadDir(filepath.Join(state, "transfer", transfer))
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	return names
}

func TestExportCompletesAndReceiptCarriesDigest(t *testing.T) {
	t.Parallel()
	f := newTransferFixture(t)
	transfer, it := uuid.NewString(), itemFor("binding", "b-1", 3)

	u := runTransfer(t, f.worker, CommandTransferExport, transfer, uuid.NewString(), it)
	if u.State != ports.CommandCompleted {
		t.Fatalf("state = %q (%s), want completed", u.State, u.Reason)
	}
	got := receiptItemOf(t, u)
	want := digestOf(archiveOf("b-1"))
	if got.Action != "export" || got.Outcome != "completed" || got.SHA256 != want || got.Size != int64(len(archiveOf("b-1"))) || got.Fence != 3 {
		t.Fatalf("receipt = %+v", got)
	}
	if !slices.Equal(f.launcher.denied, []string{"claude"}) || f.launcher.maxBytes != 1<<20 {
		t.Fatalf("launcher got deny %v and maxBytes %d", f.launcher.denied, f.launcher.maxBytes)
	}
	if files := transferDirFiles(t, f.state, transfer); len(files) != 0 {
		t.Fatalf("local archive kept after upload: %v", files)
	}
}

func TestExportRetryAfterLostAcknowledgementDoesNotExportAgain(t *testing.T) {
	t.Parallel()
	f := newTransferFixture(t)
	f.archives.loseAck = 1
	transfer, it := uuid.NewString(), itemFor("binding", "b-1", 3)

	first := runTransfer(t, f.worker, CommandTransferExport, transfer, uuid.NewString(), it)
	if first.State != ports.CommandFailed || first.Reason != reasonUploadFailed {
		t.Fatalf("first = %q/%q, want failed upload_failed", first.State, first.Reason)
	}
	second := runTransfer(t, f.worker, CommandTransferExport, transfer, uuid.NewString(), it)
	if second.State != ports.CommandCompleted {
		t.Fatalf("retry = %q (%s), want completed", second.State, second.Reason)
	}
	third := runTransfer(t, f.worker, CommandTransferExport, transfer, uuid.NewString(), it)
	if third.State != ports.CommandCompleted || receiptItemOf(t, third).SHA256 != digestOf(archiveOf("b-1")) {
		t.Fatalf("replay = %q, receipt %+v", third.State, receiptItemOf(t, third))
	}
	if f.launcher.exports != 1 {
		t.Fatalf("launcher exports = %d, want 1: a retry must not export again", f.launcher.exports)
	}
	if f.archives.uploads != 2 {
		t.Fatalf("uploads = %d, want 2 (failed, then the same archive)", f.archives.uploads)
	}
}

func TestImportDownloadsVerifiesAndCompletes(t *testing.T) {
	t.Parallel()
	f := newTransferFixture(t)
	transfer := uuid.NewString()
	it := itemFor("work_session", "ws-1", 5)
	it.SHA256, it.Size = digestOf(archiveOf("ws-1")), int64(len(archiveOf("ws-1")))
	f.archives.stored[it.ItemID] = archiveOf("ws-1")

	u := runTransfer(t, f.worker, CommandTransferImport, transfer, uuid.NewString(), it)
	if u.State != ports.CommandCompleted {
		t.Fatalf("state = %q (%s), want completed", u.State, u.Reason)
	}
	if got := receiptItemOf(t, u); got.Action != "import" || got.Outcome != "completed" || got.SHA256 != it.SHA256 || got.Size != it.Size {
		t.Fatalf("receipt = %+v", got)
	}
	if files := transferDirFiles(t, f.state, transfer); len(files) != 0 {
		t.Fatalf("local archive kept after import: %v", files)
	}
	replay := runTransfer(t, f.worker, CommandTransferImport, transfer, uuid.NewString(), it)
	if replay.State != ports.CommandCompleted || f.launcher.imports != 1 || f.archives.downloads != 1 {
		t.Fatalf("replay = %q, imports %d, downloads %d: a journaled import must not run again", replay.State, f.launcher.imports, f.archives.downloads)
	}
	if got := receiptItemOf(t, replay); got.SHA256 != it.SHA256 || got.Size != it.Size {
		t.Fatalf("import replay echoes sha %q size %d, want the command's %q and %d", got.SHA256, got.Size, it.SHA256, it.Size)
	}
}

func TestImportRetryAfterOutcomeUnknownSucceedsWhenAlreadyImported(t *testing.T) {
	t.Parallel()
	f := newTransferFixture(t)
	transfer := uuid.NewString()
	it := itemFor("binding", "b-2", 1)
	it.SHA256, it.Size = digestOf(archiveOf("b-2")), int64(len(archiveOf("b-2")))
	f.archives.stored[it.ItemID] = archiveOf("b-2")
	f.launcher.importErr = ErrLauncherNotRun

	first := runTransfer(t, f.worker, CommandTransferImport, transfer, uuid.NewString(), it)
	if first.State != ports.CommandFailed || first.Reason != reasonOutcomeUnknown {
		t.Fatalf("first = %q/%q, want failed outcome_unknown", first.State, first.Reason)
	}
	f.launcher.importErr = nil
	second := runTransfer(t, f.worker, CommandTransferImport, transfer, uuid.NewString(), it)
	if second.State != ports.CommandCompleted {
		t.Fatalf("second = %q (%s), want completed: the launcher answers already for the same archive", second.State, second.Reason)
	}
	other := it
	other.SHA256, other.Size = digestOf([]byte("other")), 5
	if conflict := runTransfer(t, f.worker, CommandTransferImport, transfer, uuid.NewString(), other); conflict.Reason != reasonArchiveConflict {
		t.Fatalf("import with another digest = %q, want archive_conflict", conflict.Reason)
	}
}

func TestImportForeignDestinationIsRefusedAndNothingIsDeleted(t *testing.T) {
	t.Parallel()
	f := newTransferFixture(t)
	transfer := uuid.NewString()
	it := itemFor("binding", "b-3", 2)
	it.SHA256, it.Size = digestOf(archiveOf("b-3")), int64(len(archiveOf("b-3")))
	f.archives.stored[it.ItemID] = archiveOf("b-3")
	f.launcher.importErr = ErrLauncherRefused

	u := runTransfer(t, f.worker, CommandTransferImport, transfer, uuid.NewString(), it)
	if u.State != ports.CommandFailed || u.Reason != reasonDestinationRefused {
		t.Fatalf("import = %q/%q, want failed destination_refused", u.State, u.Reason)
	}
	if files := transferDirFiles(t, f.state, transfer); len(files) != 0 {
		t.Fatalf("refused archive kept: %v", files)
	}
	// Removing the target after a refused import finds no copy of this transfer and never calls the launcher.
	removeTarget := it
	removeTarget.Side = sideTarget
	rm := runTransfer(t, f.worker, CommandTransferRemove, transfer, uuid.NewString(), removeTarget)
	if rm.State != ports.CommandCompleted || receiptItemOf(t, rm).Outcome != outcomeAbsent {
		t.Fatalf("remove target after refusal = %q, receipt %+v", rm.State, receiptItemOf(t, rm))
	}
	if f.launcher.removes != 0 {
		t.Fatalf("launcher remove calls = %d, want 0: a refused destination is not this transfer's", f.launcher.removes)
	}
}

func TestRemoveAbsentWritesTombstoneThatRefusesLateImport(t *testing.T) {
	t.Parallel()
	f := newTransferFixture(t)
	transfer := uuid.NewString()
	it := itemFor("binding", "b-4", 4)
	f.launcher.removeAbsent = true

	source := runTransfer(t, f.worker, CommandTransferRemove, transfer, uuid.NewString(), transferItemWithSide(it, sideSource))
	if source.State != ports.CommandCompleted || receiptItemOf(t, source).Outcome != outcomeAbsent {
		t.Fatalf("remove source = %q, receipt %+v; want completed absent", source.State, receiptItemOf(t, source))
	}
	it.SHA256, it.Size = digestOf(archiveOf("b-4")), int64(len(archiveOf("b-4")))
	f.archives.stored[it.ItemID] = archiveOf("b-4")
	late := runTransfer(t, f.worker, CommandTransferImport, transfer, uuid.NewString(), it)
	if late.State != ports.CommandFailed || late.Reason != reasonTransferRemoved {
		t.Fatalf("late import = %q/%q, want failed transfer_removed", late.State, late.Reason)
	}
	if f.archives.downloads != 0 || f.launcher.imports != 0 {
		t.Fatalf("late import reached the archive (%d downloads) or the launcher (%d imports)", f.archives.downloads, f.launcher.imports)
	}
}

func TestRemoveTargetRemovesOwnCopyOnlyWhenJournaled(t *testing.T) {
	t.Parallel()
	f := newTransferFixture(t)
	transfer := uuid.NewString()
	it := itemFor("work_session", "ws-2", 6)
	it.SHA256, it.Size = digestOf(archiveOf("ws-2")), int64(len(archiveOf("ws-2")))
	f.archives.stored[it.ItemID] = archiveOf("ws-2")
	if u := runTransfer(t, f.worker, CommandTransferImport, transfer, uuid.NewString(), it); u.State != ports.CommandCompleted {
		t.Fatalf("import = %q (%s)", u.State, u.Reason)
	}
	mismatch := transferItemWithSide(it, sideTarget)
	mismatch.SHA256 = digestOf([]byte("other"))
	if u := runTransfer(t, f.worker, CommandTransferRemove, transfer, uuid.NewString(), mismatch); u.Reason != reasonArchiveConflict {
		t.Fatalf("remove of a foreign copy = %q, want archive_conflict", u.Reason)
	}
	if f.launcher.removes != 0 {
		t.Fatalf("a copy with another digest was removed")
	}
	owned := runTransfer(t, f.worker, CommandTransferRemove, transfer, uuid.NewString(), transferItemWithSide(it, sideTarget))
	if owned.State != ports.CommandCompleted || receiptItemOf(t, owned).Outcome != outcomeCompleted || f.launcher.removes != 1 {
		t.Fatalf("remove target = %q, removes %d", owned.State, f.launcher.removes)
	}
	if got := receiptItemOf(t, owned); got.SHA256 != it.SHA256 || got.Size != it.Size {
		t.Fatalf("completed target removal echoes sha %q size %d, want the command's %q and %d", got.SHA256, got.Size, it.SHA256, it.Size)
	}
}

func TestTargetRemovalReceiptEchoesCommandDigestForCompletedAndAbsent(t *testing.T) {
	t.Parallel()
	f := newTransferFixture(t)
	transfer := uuid.NewString()
	it := itemFor("binding", "b-7", 9)
	it.SHA256, it.Size = digestOf(archiveOf("b-7")), int64(len(archiveOf("b-7")))
	f.archives.stored[it.ItemID] = archiveOf("b-7")
	target := transferItemWithSide(it, sideTarget)

	// Absent: no import of this transfer was journaled, so nothing is removed and the receipt still names the copy.
	absent := runTransfer(t, f.worker, CommandTransferRemove, transfer, uuid.NewString(), target)
	if absent.State != ports.CommandCompleted {
		t.Fatalf("absent target removal = %q (%s), want completed", absent.State, absent.Reason)
	}
	if got := receiptItemOf(t, absent); got.Outcome != outcomeAbsent || got.SHA256 != it.SHA256 || got.Size != it.Size {
		t.Fatalf("absent receipt = %+v, want outcome absent with the command's sha256 and size", got)
	}

	// Completed: a copy journaled by this transfer's import is removed, and the receipt echoes the same digest.
	other := itemFor("binding", "b-8", 9)
	other.SHA256, other.Size = digestOf(archiveOf("b-8")), int64(len(archiveOf("b-8")))
	f.archives.stored[other.ItemID] = archiveOf("b-8")
	if u := runTransfer(t, f.worker, CommandTransferImport, transfer, uuid.NewString(), other); u.State != ports.CommandCompleted {
		t.Fatalf("import = %q (%s)", u.State, u.Reason)
	}
	completed := runTransfer(t, f.worker, CommandTransferRemove, transfer, uuid.NewString(), transferItemWithSide(other, sideTarget))
	if completed.State != ports.CommandCompleted {
		t.Fatalf("completed target removal = %q (%s)", completed.State, completed.Reason)
	}
	if got := receiptItemOf(t, completed); got.Outcome != outcomeCompleted || got.SHA256 != other.SHA256 || got.Size != other.Size {
		t.Fatalf("completed receipt = %+v, want outcome completed with the command's sha256 and size", got)
	}
}

func TestCutOffVerbReportsOutcomeUnknown(t *testing.T) {
	t.Parallel()
	f := newTransferFixture(t)
	f.launcher.exportErr = ErrLauncherNotRun
	u := runTransfer(t, f.worker, CommandTransferExport, uuid.NewString(), uuid.NewString(), itemFor("binding", "b-5", 1))
	if u.State != ports.CommandFailed || u.Reason != reasonOutcomeUnknown {
		t.Fatalf("cut-off export = %q/%q, want failed outcome_unknown", u.State, u.Reason)
	}
	if got := receiptItemOf(t, u); got.Reason != reasonOutcomeUnknown || got.Action != "export" {
		t.Fatalf("receipt = %+v", got)
	}
}

func TestInvalidArgumentsAreRefusedWithoutReceipt(t *testing.T) {
	t.Parallel()
	f := newTransferFixture(t)
	bad := itemFor("binding", "b-6", 1)
	bad.ItemID = digestOf([]byte("not this item"))
	u := runTransfer(t, f.worker, CommandTransferExport, uuid.NewString(), uuid.NewString(), bad)
	if u.State != ports.CommandFailed || u.Reason != reasonInvalidArgs || u.Result != nil {
		t.Fatalf("item id that is not the hash of kind and ref = %+v", u)
	}
	if f.launcher.exports != 0 {
		t.Fatalf("an invalid command reached the launcher")
	}
}

func TestReadyNeedsProductionLayoutAndContract(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name     string
		layout   bool
		contract transferContractFake
		want     bool
	}{
		{"production with contract", true, transferContractFake{ok: true}, true},
		{"older launcher", true, transferContractFake{ok: false}, false},
		{"probe failed", true, transferContractFake{ok: true, err: errors.New("cut off")}, false},
		{"other layout", false, transferContractFake{ok: true}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w, err := NewTransferWorker(TransferConfig{StateRoot: t.TempDir(), Layout: tc.layout, Launcher: &transferLauncherFake{}, Archives: &transferArchivesFake{}, Ledger: &transferLedgerFake{}, Contract: tc.contract})
			if err != nil {
				t.Fatal(err)
			}
			if got := w.Ready(context.Background()); got != tc.want {
				t.Fatalf("Ready = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestProbeAnnouncesTransferFeatureOnlyWhenReady(t *testing.T) {
	t.Parallel()
	for _, ready := range []bool{true, false} {
		w := New(nil, Config{Executors: map[string]ports.CLIExecutor{"codex": transferProbeExecutor{caps: ports.Capabilities{Executor: "codex"}}}, Transfers: readinessFake{ok: ready}}, slog.New(slog.DiscardHandler))
		infos := w.Probe(context.Background())
		if len(infos) != 1 {
			t.Fatalf("probed executors = %d, want 1", len(infos))
		}
		var features []string
		if err := json.Unmarshal(infos[0].Capabilities, &features); err != nil {
			t.Fatal(err)
		}
		if has := slices.Contains(features, orch.TransferFeature); has != ready {
			t.Fatalf("ready=%v: announced %v", ready, features)
		}
	}
}

func TestRouterSendsTransfersWithoutWorkSessions(t *testing.T) {
	t.Parallel()
	var transfers, defaults []string
	router := CommandRouter{
		Transfers: recordingHandler{kinds: &transfers},
		Default:   recordingHandler{kinds: &defaults},
	}
	for _, kind := range []string{CommandTransferExport, CommandTransferImport, CommandTransferRemove, ports.CommandLoginStart} {
		router.Handle(context.Background(), ports.HostCommand{Kind: kind}, func(ports.HostCommandUpdate) {})
	}
	if !slices.Equal(transfers, []string{CommandTransferExport, CommandTransferImport, CommandTransferRemove}) {
		t.Fatalf("transfer kinds routed to Transfers = %v", transfers)
	}
	if !slices.Equal(defaults, []string{ports.CommandLoginStart}) {
		t.Fatalf("other kinds routed to Default = %v", defaults)
	}
}

// transferItemWithSide returns it with the side of a remove set.
func transferItemWithSide(it transferItem, side string) transferItem {
	it.Side = side
	return it
}

// transferProbeExecutor answers the capability probe; the other CLI methods are never called by the probe.
type transferProbeExecutor struct {
	ports.CLIExecutor
	caps ports.Capabilities
}

// Probe returns the configured capabilities.
func (e transferProbeExecutor) Probe(context.Context) (ports.Capabilities, error) {
	return e.caps, nil
}

// readinessFake reports a fixed transfer readiness.
type readinessFake struct{ ok bool }

// Ready returns the configured answer.
func (r readinessFake) Ready(context.Context) bool { return r.ok }

// recordingHandler records the kinds of the commands it receives.
type recordingHandler struct{ kinds *[]string }

// Handle records the command kind.
func (h recordingHandler) Handle(_ context.Context, cmd ports.HostCommand, _ func(ports.HostCommandUpdate)) {
	*h.kinds = append(*h.kinds, cmd.Kind)
}

// A download that fails before the launcher runs leaves the journal at intent_download. A removal of the target then
// takes no copy of this transfer: the launcher is not called at all, so a foreign destination is left as it is.
func TestDownloadFailureLeavesTheForeignDestinationAlone(t *testing.T) {
	t.Parallel()
	f := newTransferFixture(t)
	transfer := uuid.NewString()
	it := itemFor("binding", "b-6", 1)
	it.SHA256, it.Size = digestOf(archiveOf("b-6")), int64(len(archiveOf("b-6")))
	// The archive is not stored, so the download fails before the launcher is reached.
	u := runTransfer(t, f.worker, CommandTransferImport, transfer, uuid.NewString(), it)
	if u.State != ports.CommandFailed || u.Reason != reasonDownloadFailed {
		t.Fatalf("import = %q/%q, want failed download_failed", u.State, u.Reason)
	}
	if f.launcher.imports != 0 {
		t.Fatalf("launcher imports = %d after a failed download, want 0", f.launcher.imports)
	}
	if e := f.ledger.entries[transfer+"/"+it.ItemID+"/import"]; e.State != stateIntentDownload {
		t.Fatalf("journal after a failed download = %q, want intent_download", e.State)
	}
	rm := runTransfer(t, f.worker, CommandTransferRemove, transfer, uuid.NewString(), transferItemWithSide(it, sideTarget))
	if rm.State != ports.CommandCompleted || receiptItemOf(t, rm).Outcome != outcomeAbsent {
		t.Fatalf("remove target = %q, receipt %+v; want completed absent", rm.State, receiptItemOf(t, rm))
	}
	if f.launcher.removes != 0 || f.launcher.imports != 0 {
		t.Fatalf("launcher reached (%d removes, %d imports): a destination this transfer never placed must not be touched", f.launcher.removes, f.launcher.imports)
	}
}

// A retry whose download fails must not downgrade a launcher intent to intent_download: an earlier verb that was cut
// off may have placed the copy, so a later removal still asks the launcher and then removes its own copy.
func TestFailedRetryKeepsTheLauncherIntent(t *testing.T) {
	t.Parallel()
	f := newTransferFixture(t)
	transfer := uuid.NewString()
	it := itemFor("binding", "b-7", 4)
	it.SHA256, it.Size = digestOf(archiveOf("b-7")), int64(len(archiveOf("b-7")))
	f.archives.stored[it.ItemID] = archiveOf("b-7")
	f.launcher.importErr = ErrLauncherNotRun
	if u := runTransfer(t, f.worker, CommandTransferImport, transfer, uuid.NewString(), it); u.Reason != reasonOutcomeUnknown {
		t.Fatalf("cut-off import = %q, want outcome_unknown", u.Reason)
	}
	delete(f.archives.stored, it.ItemID)
	f.launcher.importErr = nil
	if u := runTransfer(t, f.worker, CommandTransferImport, transfer, uuid.NewString(), it); u.Reason != reasonDownloadFailed {
		t.Fatalf("retry = %q, want download_failed", u.Reason)
	}
	if e := f.ledger.entries[transfer+"/"+it.ItemID+"/import"]; e.State != stateIntentImport {
		t.Fatalf("a failed retry wrote %q, want intent_import kept", e.State)
	}
	f.archives.stored[it.ItemID] = archiveOf("b-7")
	rm := runTransfer(t, f.worker, CommandTransferRemove, transfer, uuid.NewString(), transferItemWithSide(it, sideTarget))
	if rm.State != ports.CommandCompleted || receiptItemOf(t, rm).Outcome != outcomeCompleted || f.launcher.removes != 1 {
		t.Fatalf("remove target = %q (%s), removes %d; the launcher must be asked and its copy removed", rm.State, rm.Reason, f.launcher.removes)
	}
}

// A busy launcher may still be finishing an earlier import of the item. The journal keeps the intent, the import reports
// outcome_unknown, and a removal waits: it reports busy and calls neither the launcher's remove nor settles the copy.
// A later call that the launcher answers proves the state, and the removal then goes ahead.
func TestBusyLauncherKeepsTheImportUnsettled(t *testing.T) {
	t.Parallel()
	f := newTransferFixture(t)
	transfer := uuid.NewString()
	it := itemFor("work_session", "ws-3", 3)
	it.SHA256, it.Size = digestOf(archiveOf("ws-3")), int64(len(archiveOf("ws-3")))
	f.archives.stored[it.ItemID] = archiveOf("ws-3")
	journal := transfer + "/" + it.ItemID + "/import"
	f.launcher.importErr = ErrLauncherBusy
	if u := runTransfer(t, f.worker, CommandTransferImport, transfer, uuid.NewString(), it); u.State != ports.CommandFailed || u.Reason != reasonOutcomeUnknown {
		t.Fatalf("busy import = %q/%q, want failed outcome_unknown", u.State, u.Reason)
	}
	if e := f.ledger.entries[journal]; e.State != stateIntentImport {
		t.Fatalf("journal after a busy import = %q, want intent_import, not refused", e.State)
	}
	removeTarget := transferItemWithSide(it, sideTarget)
	if u := runTransfer(t, f.worker, CommandTransferRemove, transfer, uuid.NewString(), removeTarget); u.State != ports.CommandFailed || u.Reason != reasonBusy {
		t.Fatalf("remove while busy = %q/%q, want failed busy", u.State, u.Reason)
	}
	if f.launcher.removes != 0 {
		t.Fatalf("launcher remove calls = %d while busy, want 0", f.launcher.removes)
	}
	if e := f.ledger.entries[journal]; e.State != stateIntentImport {
		t.Fatalf("journal after a busy removal = %q, want intent_import", e.State)
	}
	f.launcher.importErr = nil
	rm := runTransfer(t, f.worker, CommandTransferRemove, transfer, uuid.NewString(), removeTarget)
	if rm.State != ports.CommandCompleted || receiptItemOf(t, rm).Outcome != outcomeCompleted || f.launcher.removes != 1 {
		t.Fatalf("remove after the holder finished = %q (%s), removes %d", rm.State, rm.Reason, f.launcher.removes)
	}
}

// A removal whose probe the launcher refuses, because the destination holds content that is not this transfer's,
// reports destination_unproven and touches neither the target nor the journal.
func TestRefusedProbeNeverRemovesTheTarget(t *testing.T) {
	t.Parallel()
	f := newTransferFixture(t)
	transfer := uuid.NewString()
	it := itemFor("binding", "b-8", 5)
	it.SHA256, it.Size = digestOf(archiveOf("b-8")), int64(len(archiveOf("b-8")))
	f.archives.stored[it.ItemID] = archiveOf("b-8")
	journal := transfer + "/" + it.ItemID + "/import"
	f.launcher.importErr = ErrLauncherNotRun
	if u := runTransfer(t, f.worker, CommandTransferImport, transfer, uuid.NewString(), it); u.Reason != reasonOutcomeUnknown {
		t.Fatalf("cut-off import = %q, want outcome_unknown", u.Reason)
	}
	f.launcher.importErr = ErrLauncherRefused
	rm := runTransfer(t, f.worker, CommandTransferRemove, transfer, uuid.NewString(), transferItemWithSide(it, sideTarget))
	if rm.State != ports.CommandFailed || rm.Reason != reasonDestinationUnproven {
		t.Fatalf("remove with a refused probe = %q/%q, want failed destination_unproven", rm.State, rm.Reason)
	}
	if f.launcher.removes != 0 {
		t.Fatalf("launcher remove calls = %d after a refused probe, want 0", f.launcher.removes)
	}
	if e := f.ledger.entries[journal]; e.State != stateIntentImport {
		t.Fatalf("journal after a refused probe = %q, want intent_import", e.State)
	}
}

// TestOwnershipProbeNeedsTheCopysSizeAndDigest shows that a copy removal whose ownership must be probed by download
// carries the size and digest of its archive. Without the size the host refuses the command before it touches the
// target; with them the probe fetches the archive, proves the copy and removes it.
func TestOwnershipProbeNeedsTheCopysSizeAndDigest(t *testing.T) {
	t.Parallel()
	f := newTransferFixture(t)
	transfer := uuid.NewString()
	it := itemFor("binding", "b-9", 5)
	it.SHA256, it.Size = digestOf(archiveOf("b-9")), int64(len(archiveOf("b-9")))
	f.archives.stored[it.ItemID] = archiveOf("b-9")
	f.launcher.importErr = ErrLauncherNotRun
	if u := runTransfer(t, f.worker, CommandTransferImport, transfer, uuid.NewString(), it); u.Reason != reasonOutcomeUnknown {
		t.Fatalf("cut-off import = %q, want outcome_unknown", u.Reason)
	}
	f.launcher.importErr = nil
	downloads := f.archives.downloads

	unsized := transferItemWithSide(it, sideTarget)
	unsized.Size = 0
	if rm := runTransfer(t, f.worker, CommandTransferRemove, transfer, uuid.NewString(), unsized); rm.State != ports.CommandFailed || rm.Reason != reasonInvalidArgs {
		t.Fatalf("copy removal without a size = %q/%q, want failed invalid_args", rm.State, rm.Reason)
	}
	if f.archives.downloads != downloads || f.launcher.removes != 0 {
		t.Fatalf("a copy removal without a size downloaded %d times and removed %d times", f.archives.downloads-downloads, f.launcher.removes)
	}

	rm := runTransfer(t, f.worker, CommandTransferRemove, transfer, uuid.NewString(), transferItemWithSide(it, sideTarget))
	if rm.State != ports.CommandCompleted || f.archives.downloads != downloads+1 || f.launcher.removes != 1 {
		t.Fatalf("copy removal with the command's size and digest = %q (%s), downloads %d, removes %d",
			rm.State, rm.Reason, f.archives.downloads-downloads, f.launcher.removes)
	}
}
