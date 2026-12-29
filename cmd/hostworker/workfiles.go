package main

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/adapters/attachmentmedia"
	"github.com/shanja-glinka/agent-threads/services/main/internal/platform/config"
	"github.com/shanja-glinka/agent-threads/services/main/internal/platform/machinehttp"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workv1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/hostclient"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/hostfiles"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/videoengine"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/workapi"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/hostworker"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/projectjobs"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/workruntime"
)

// workFilesIdle is how long a stream of the bytes of a file may stay without a byte before it is cut off.
const workFilesIdle = time.Minute

// workFilesCoreTimeout bounds one call to the socket of the work core made by the inbound path of the files.
const workFilesCoreTimeout = 10 * time.Second

// workFilesTurnBudget is the byte budget of the copies one turn holds in its session.
const workFilesTurnBudget = 50 << 20

// storeUnavailable reports an error of opening the store that means "this place cannot hold the store": no permission, or a
// read-only file system. Every other error (a damaged store, a lock held by another process) stays an error of the start.
func storeUnavailable(err error) bool {
	return errors.Is(err, fs.ErrPermission) || errors.Is(err, syscall.EROFS)
}

// workFilesDirName is the directory of the store of the files of a Work inside the state root when none is configured.
const workFilesDirName = "workfiles"

// registrationGeneration is the registration generation of this process as the file calls of the computer carry it. The worker is built after
// the files (its configuration takes them), so the generation is set once the worker exists; a call before that carries none (IMPL-084
// phase 4-O4 C3). It is safe for concurrent use.
type registrationGeneration struct {
	source atomic.Pointer[func() int64]
}

// set makes current the source of the generation.
func (g *registrationGeneration) set(current func() int64) {
	g.source.Store(&current)
}

// value returns the generation the source reports, or 0 before a source is set.
func (g *registrationGeneration) value() int64 {
	if current := g.source.Load(); current != nil {
		return (*current)()
	}
	return 0
}

// newWorkFiles opens the store of the files of a Work of this computer and builds the transfer between it and Core
// (IMPL-071 P7, stage 3). The store is exclusive to this process, its directory lies in the state root (outside every folder
// and session of a turn), and a loop sweeps it on the configured interval. The transfer is held for stage 4: no turn calls it
// yet. A platform without the store, and a signer that cannot sign a stream, give no transfer and the host announces nothing.
// The returned function closes the store and is called after every loop ended.
func newWorkFiles(cfg config.HostWorkerConfig, state, workCoreDir string, workCoreOn bool, signer machinehttp.Signer, loops *hostworker.Loops, logger *slog.Logger, generation *registrationGeneration, speech *speechTools) (*hostworker.WorkFileTransfer, func(), error) {
	streamSigner, ok := signer.(hostclient.WorkFileSigner)
	if !ok || cfg.Fake {
		return nil, func() {}, nil
	}
	dir := cfg.WorkFilesDir
	if dir == "" {
		dir = filepath.Join(state, workFilesDirName)
	}
	dir, err := filepath.Abs(dir)
	if err != nil {
		return nil, nil, err
	}
	store, err := hostfiles.OpenStore(hostfiles.Config{Dir: dir, MaxTotalBytes: cfg.WorkFilesMaxBytes, MaxWorkBytes: cfg.WorkFilesMaxWorkBytes})
	if errors.Is(err, hostfiles.ErrUnsupported) {
		return nil, func() {}, nil
	}
	if storeUnavailable(err) {
		// A host whose state root does not let this process make the directory runs without the files of a Work and says so: the
		// files are one ability of the host, and their absence must not stop its turns (a shared worker, 16 November
		// 2026: the whole host worker stopped on "permission denied" and the deployment failed its health check).
		logger.Warn("work files disabled: the store cannot be created", slog.String("dir", dir), slog.Any("error", err))
		return nil, func() {}, nil
	}
	if err != nil {
		return nil, nil, err
	}
	closeStore := func() { _ = store.Close() }
	stream, err := machinehttp.NewStreamClient(workFilesIdle)
	if err != nil {
		closeStore()
		return nil, nil, err
	}
	client, err := hostclient.NewWorkFiles(cfg.OrchURL, cfg.HostID, stream, streamSigner)
	if err != nil {
		closeStore()
		return nil, nil, err
	}
	// The file calls carry the registration generation of this process (IMPL-084 phase 4-O4 C3).
	client.BindGeneration(generation.value)
	sweepRef := &sweepHandle{}
	busy := &fileBusy{}
	transfer, err := hostworker.NewWorkFileTransfer(workFileStore{store: store, reclaim: sweepRef.run, busy: busy}, client, hostworker.WorkFileRetry{})
	if err != nil {
		closeStore()
		return nil, nil, err
	}
	transfer.SetKeptDir(state)
	if workCoreDir != "" {
		// The work core of this computer keeps the pictures in its data directory; the directory appears with the first look.
		transfer.SetPageShot(func(workID, executionRequestID string) ([]byte, bool) {
			jobs, err := projectjobs.OpenStore(projectjobs.Dir(workCoreDir), nil)
			if err != nil {
				return nil, false
			}
			return workruntime.AttemptPicture(&projectjobs.Service{Store: jobs}, workID, executionRequestID)
		})
	}
	transfer.SetAttachmentReader(attachmentmedia.New(attachmentmedia.Config{
		FFmpeg: cfg.FFmpeg, FindFFmpeg: installedAttachmentFFmpeg,
	}))
	interval := cfg.WorkFilesSweepInterval
	var facts func(context.Context) ([]workv1.KnownFile, error)
	if workCoreOn && workCoreDir != "" {
		known := workapi.NewClient(filepath.Join(workCoreDir, workSocketName), workFilesCoreTimeout)
		facts = known.KnownFiles
		if speech != nil {
			transfer.SetTranscripts(known, speech)
		}
	}
	sweeper := &workFileSweeper{store: store, facts: facts, logger: logger, busy: busy}
	sweepRef.set(sweeper)
	loops.Go(func(ctx context.Context) { sweepWorkFiles(ctx, sweeper, interval, logger) })
	if workCoreOn && workCoreDir != "" {
		// The inbound path: the work core keeps the state of each file of a message, this process the bytes, so this process drives the
		// transfer of the pending ones, at start and then on a timer (IMPL-071 P7, stage 4).
		core := workapi.NewClient(filepath.Join(workCoreDir, workSocketName), workFilesCoreTimeout)
		inbox, err := hostworker.NewWorkFileInbox(workFileCore{client: core}, transfer, logger)
		if err != nil {
			closeStore()
			return nil, nil, err
		}
		// A turn that starts while a file of its messages is pending asks this inbox to receive it at once and waits a short window.
		transfer.SetDelivery(inbox, cfg.WorkFilesDeliveryWait)
		loops.Go(inbox.Run)
	}
	return transfer, closeStore, nil
}

// installedAttachmentFFmpeg reuses the owner's verified, bundled video toolset.
// Resolve on demand so the install started by workcore need not finish at host startup.
func installedAttachmentFFmpeg() string {
	layout, _ := resolveLayout("")
	home, _ := os.UserHomeDir()
	root, _ := videoengine.ToolsRoot(layout.Home, home)
	if root == "" {
		return ""
	}
	tools, err := videoengine.Locate(root)
	if err != nil {
		return ""
	}
	ffmpeg, err := tools.FFmpeg()
	if err != nil {
		return ""
	}
	return ffmpeg
}

// sweepWorkFiles removes what the store no longer needs, at once and then on every interval until ctx ends.
func sweepWorkFiles(ctx context.Context, s *workFileSweeper, interval time.Duration, logger *slog.Logger) {
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		res, err := s.sweep(ctx, 0)
		switch {
		case err != nil:
			logger.WarnContext(ctx, "work file store sweep failed", slog.String("error", err.Error()))
		case res.TempRemoved+res.OrphansRemoved+res.Evicted > 0:
			logger.InfoContext(ctx, "work file store swept", slog.Int("temp", res.TempRemoved), slog.Int("orphans", res.OrphansRemoved), slog.Int("evicted", res.Evicted), slog.Int64("freed_bytes", res.FreedBytes))
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// workFileSweeper is the housekeeping of the store with what the work core knows: a file with no record of the core is an orphan (a copy a
// refused prepare left), a file whose transfer is settled (stored in Core, delivered, or failed) may be given up when a limit needs room,
// and the work of a file is the work of its record. Without the core (it is not running, or does not answer) only the temporary files go and
// nothing is evicted: the safe default of the sweep. One sweep runs at a time.
type workFileSweeper struct {
	mu     sync.Mutex
	store  *hostfiles.Store
	facts  func(context.Context) ([]workv1.KnownFile, error)
	logger *slog.Logger
	// busy names the files an operation of this process holds (a put, a capture, a copy made for a turn, a file opened for an upload): the
	// sweep never gives such a file up, whatever the core says about its transfer. Nil means nothing is busy.
	busy *fileBusy
}

// sweep runs one sweep with the facts of the core read now.
func (s *workFileSweeper) sweep(ctx context.Context, reserve int64) (hostfiles.SweepResult, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	in := hostfiles.SweepInput{Now: time.Now(), Reserve: reserve}
	if s.busy != nil {
		in.Busy = s.busy.is
	}
	if s.facts != nil {
		known, err := s.facts(ctx)
		if err != nil {
			s.logger.DebugContext(ctx, "work files known to the core not read; the sweep keeps every copy", slog.String("error", err.Error()))
		} else {
			byID := make(map[string]workv1.KnownFile, len(known))
			for _, k := range known {
				byID[k.FileID] = k
			}
			in.Known = func(id string) bool { _, ok := byID[id]; return ok }
			in.Confirmed = func(id string) bool { return byID[id].Settled }
			in.WorkOf = func(id string) string { return byID[id].WorkID }
		}
	}
	return s.store.Sweep(in)
}

// sweepHandle lets the store adapter, which is built before the sweeper, call it.
type sweepHandle struct {
	mu sync.Mutex
	s  *workFileSweeper
}

func (h *sweepHandle) set(s *workFileSweeper) {
	h.mu.Lock()
	h.s = s
	h.mu.Unlock()
}

// run sweeps now for a file of n bytes about to be put; it does nothing before the sweeper exists.
func (h *sweepHandle) run(ctx context.Context, n int64) {
	h.mu.Lock()
	s := h.s
	h.mu.Unlock()
	if s != nil {
		_, _ = s.sweep(ctx, n)
	}
}

// workFileStore adapts the store of the computer to the port of the transfer.
type workFileStore struct {
	store *hostfiles.Store
	// reclaim frees what the sweep may give up; it runs before a put that the byte limit would refuse, because a refused put has already
	// read its bytes (and the file of the transfer would fail for good with store_full), and after a capture the limit refused. Nil frees
	// nothing.
	reclaim func(ctx context.Context, n int64)
	// busy is what the sweep must not give up; nil marks nothing.
	busy *fileBusy
}

// workFileOpenGrace is how long a file opened for an upload stays busy after it was opened: the descriptor leaves the adapter, so the end of
// its use is not seen, and an upload that retries opens the file again.
const workFileOpenGrace = 5 * time.Minute

// fileBusy counts the files that operations of this process hold, so the sweep leaves them alone (IMPL-071 P7: the files of the transfers
// under way and the copies a turn opens are never given up). It is safe for concurrent use; a nil value marks and reports nothing.
type fileBusy struct {
	mu     sync.Mutex
	active map[string]int
	opened map[string]time.Time
	now    func() time.Time
}

func (b *fileBusy) clock() time.Time {
	if b.now != nil {
		return b.now()
	}
	return time.Now()
}

// hold marks the file busy until the returned function is called.
func (b *fileBusy) hold(id string) func() {
	if b == nil {
		return func() {}
	}
	b.mu.Lock()
	if b.active == nil {
		b.active = map[string]int{}
	}
	b.active[id]++
	b.mu.Unlock()
	var once sync.Once
	return func() {
		once.Do(func() {
			b.mu.Lock()
			b.active[id]--
			if b.active[id] <= 0 {
				delete(b.active, id)
			}
			b.mu.Unlock()
		})
	}
}

// markOpened marks the file busy for [workFileOpenGrace].
func (b *fileBusy) markOpened(id string) {
	if b == nil {
		return
	}
	now := b.clock()
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.opened == nil {
		b.opened = map[string]time.Time{}
	}
	for k, at := range b.opened {
		if now.Sub(at) >= workFileOpenGrace {
			delete(b.opened, k)
		}
	}
	b.opened[id] = now
}

// is reports whether an operation holds the file now.
func (b *fileBusy) is(id string) bool {
	if b == nil {
		return false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.active[id] > 0 {
		return true
	}
	at, ok := b.opened[id]
	return ok && b.clock().Sub(at) < workFileOpenGrace
}

var _ hostworker.WorkFileStore = workFileStore{}

// Put implements [hostworker.WorkFileStore].
func (s workFileStore) Put(ctx context.Context, id string, r io.Reader, limit int64) (hostworker.WorkFilePut, error) {
	defer s.busy.hold(id)()
	if s.reclaim != nil && s.store.NeedsRoom(limit) {
		s.reclaim(ctx, limit)
	}
	res, err := s.store.Put(ctx, id, r, limit)
	if err != nil {
		return hostworker.WorkFilePut{}, err
	}
	return hostworker.WorkFilePut{Size: res.Size, SHA256: res.SHA256}, nil
}

// Open implements [hostworker.WorkFileStore].
func (s workFileStore) Open(id string) (*os.File, error) {
	f, err := s.store.Open(id)
	if err == nil {
		s.busy.markOpened(id)
	}
	return f, err
}

var _ hostworker.WorkFileSessions = workFileStore{}

// OpenSession implements [hostworker.WorkFileSessions]: it pins the session directory of a turn and makes its copies relative to it.
func (s workFileStore) OpenSession(dir string) (hostworker.WorkFileSession, error) {
	root, err := hostfiles.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	return &workFileSession{store: s.store, root: root, budget: hostfiles.NewTurnBudget(workFilesTurnBudget), busy: s.busy}, nil
}

// workFileSession is the session of one turn: the pinned directory and the budget of its copies.
type workFileSession struct {
	store  *hostfiles.Store
	root   *hostfiles.Root
	budget *hostfiles.TurnBudget
	busy   *fileBusy
}

// Copy implements [hostworker.WorkFileSession].
func (s *workFileSession) Copy(ctx context.Context, id, name string) (string, error) {
	defer s.busy.hold(id)()
	c, err := s.store.Materialize(ctx, s.root, s.budget, id, name, false)
	if err != nil {
		return "", err
	}
	return c.RelPath, nil
}

// CopyForRequest implements [hostworker.WorkFileSession].
func (s *workFileSession) CopyForRequest(ctx context.Context, id, name string) (string, error) {
	defer s.busy.hold(id)()
	c, err := s.store.Materialize(ctx, s.root, s.budget, id, name, true)
	if err != nil {
		return "", err
	}
	return c.RelPath, nil
}

// Release implements [hostworker.WorkFileSession].
func (s *workFileSession) Release() error { return s.store.Release(s.root, s.budget) }

// Close implements [hostworker.WorkFileSession].
func (s *workFileSession) Close() error { return s.root.Close() }

var _ hostworker.WorkFileSources = workFileStore{}

// OpenSource implements [hostworker.WorkFileSources]: it pins the folder or the session of a turn as the root a source is read from.
func (s workFileStore) OpenSource(dir string) (hostworker.WorkFileSource, error) {
	root, err := hostfiles.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	return &workFileSource{store: s.store, root: root, reclaim: s.reclaim, busy: s.busy}, nil
}

// workFileSource is a pinned root of sources.
type workFileSource struct {
	store   *hostfiles.Store
	root    *hostfiles.Root
	reclaim func(ctx context.Context, n int64)
	busy    *fileBusy
}

// Capture implements [hostworker.WorkFileSource]: one pass from the open source into the store, under the export filter and the
// protected paths of the profile (relative to this root), at most one file of a Work. A store that is full (the limit of the bytes of the
// computer, with the copies Core confirmed taking the room) is not the end of the file: the sweep gives up what it may, the copies the
// core confirmed and no operation holds, as it does for an inbound put, and the capture is made once more. The source is read again, so a
// source that changed meanwhile is refused as usual; a store that stays full after that refuses with store_full, which the transfer
// reports to Core as before.
func (s *workFileSource) Capture(ctx context.Context, rel, id string, protected []string) (hostworker.WorkFilePut, error) {
	defer s.busy.hold(id)()
	res, err := s.store.Capture(ctx, s.root, rel, id, hostfiles.Filter{Paths: protected}, workFileLimit)
	if errors.Is(err, hostfiles.ErrStoreFull) && s.reclaim != nil {
		s.reclaim(ctx, hostfiles.NeededBytes(err, workFileLimit))
		res, err = s.store.Capture(ctx, s.root, rel, id, hostfiles.Filter{Paths: protected}, workFileLimit)
	}
	if err != nil {
		return hostworker.WorkFilePut{}, err
	}
	return hostworker.WorkFilePut{Size: res.Size, SHA256: res.SHA256}, nil
}

// Close implements [hostworker.WorkFileSource].
func (s *workFileSource) Close() error { return s.root.Close() }

// workFileLimit is the largest file of a Work: 25 MiB.
const workFileLimit = 25 << 20

// workFileCore adapts the socket client of the work core to the port of the inbound path.
type workFileCore struct{ client *workapi.Client }

var _ hostworker.WorkFileCore = workFileCore{}

// PendingFiles implements [hostworker.WorkFileCore].
func (c workFileCore) PendingFiles(ctx context.Context) ([]workv1.PendingFile, error) {
	return c.client.PendingFiles(ctx)
}

// SettleFile implements [hostworker.WorkFileCore].
func (c workFileCore) SettleFile(ctx context.Context, workID, commandID, fileID string, delivered bool, reason string) error {
	return c.client.SettleFile(ctx, workID, commandID, fileID, delivered, reason)
}

var _ hostworker.WorkFileOutCore = workFileCore{}

// PendingOutFiles implements [hostworker.WorkFileOutCore].
func (c workFileCore) PendingOutFiles(ctx context.Context) ([]workv1.PendingOutFile, error) {
	return c.client.PendingOutFiles(ctx)
}

// SettleOutFile implements [hostworker.WorkFileOutCore].
func (c workFileCore) SettleOutFile(ctx context.Context, workID, commandID, fileID string, stored bool, reason string) error {
	return c.client.SettleOutFile(ctx, workID, commandID, fileID, stored, reason)
}

// Size implements [hostworker.WorkFileStore]: an id the store does not hold is not an error.
func (s workFileStore) Size(id string) (size int64, ok bool, err error) {
	info, err := s.store.Stat(id)
	if errors.Is(err, hostfiles.ErrNotFound) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, err
	}
	return info.Size, true, nil
}
