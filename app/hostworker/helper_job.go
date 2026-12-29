package hostworker

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	orch "github.com/shanja-glinka/agent-threads/services/main/internal/domain/orchestration"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/loopv1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/orchv1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workfilesv1"
)

// A long job on this computer (D-238) is a chain of helper runs, its legs, in one kept folder. The root of the job holds the helper's
// folder and, outside the reach of the helper, two records of the program: what the job already sent and how long its leg worked
// (job.json), and the finished result whose files are still on their way (delivery.json). The lock of the root, the mark of the running
// attempt and the proof of its end are those of a task session.
const (
	// jobRootPrefix starts the name of the root of a job in the sessions directory.
	jobRootPrefix = "job-"
	// jobStateName and jobDeliveryName are the two records of the root.
	jobStateName    = "job.json"
	jobDeliveryName = "delivery.json"
	// maxJobStateBytes and maxJobDeliveryBytes bound the records read back.
	maxJobStateBytes    = 8 << 20
	maxJobDeliveryBytes = 64 << 20
	// jobClockEvery is how often the time of a running leg is written down, so that a crash loses no more than that.
	jobClockEvery = 15 * time.Second
	// jobDeliverEvery is how often an unfinished delivery is tried again; each try also renews the lease of its leg.
	jobDeliverEvery = 10 * time.Second
	// jobDeliverFor ends the tries: the result then names where each file stays. It is shorter than the life of the kept copies.
	jobDeliverFor = helperKeptFor - 24*time.Hour
	// jobResendAfter is when a file sent for a result that is still not out is sent again: Core keeps an unpublished file for two days.
	jobResendAfter = 24 * time.Hour
	// jobRefusedMax is how many answers in a row may say that the leg or the file is not known before the file stays here.
	jobRefusedMax = 6
	// jobFinishedBytesMax is how much the folders of finished jobs may hold together; past it the oldest go first, none younger than
	// jobKeptAtLeast. The folder of an unfinished job goes only by its age.
	jobFinishedBytesMax int64 = 5 << 30
	jobKeptAtLeast            = 24 * time.Hour
)

// jobState is what the program knows of a job between its legs.
type jobState struct {
	Key string `json:"key"`
	Leg int    `json:"leg"`
	// Done is true once the result of the last leg was taken by the server.
	Done bool `json:"done"`
	// Sent are the SHA-256 digests (hex) of the files that came to the chat with a result the server took: the same bytes are not sent twice.
	Sent []string `json:"sent,omitempty"`
	// LastSent are the digests the result of leg LastSentLeg added. The server says with the next leg whether the chat showed that result: when
	// the owner stopped the job in the same moment, it did not, and these files are sent again.
	LastSent    []string `json:"lastSent,omitempty"`
	LastSentLeg int      `json:"lastSentLeg,omitempty"`
	// Skills are the digests of the skill files copied in by any leg; such a file is never sent.
	Skills []string `json:"skills,omitempty"`
	Run    *jobRun  `json:"run,omitempty"`
}

// jobRun is the clock of the last leg on disk.
type jobRun struct {
	Attempt   string    `json:"attempt"`
	StartedAt time.Time `json:"startedAt"`
	// RanMS is how long the CLI had worked at the last mark; the sleep of the computer is not in it. Nil until the CLI starts.
	RanMS *int64 `json:"ranMs,omitempty"`
}

// jobDelivery is the finished result of a leg until the server takes it. Everything a repeat needs is in it, so no model runs again for it.
type jobDelivery struct {
	Attempt    string        `json:"attempt"`
	Fence      int64         `json:"fence"`
	LeaseTTL   time.Duration `json:"leaseTtl"`
	Trace      string        `json:"trace,omitempty"`
	Seq        int           `json:"seq"`
	ComputedAt time.Time     `json:"computedAt"`
	// Refused counts the answers in a row that did not know the leg or the file.
	Refused int       `json:"refused,omitempty"`
	Files   []jobFile `json:"files"`
	// Receipt is the result without its files.
	Receipt resultReceipt `json:"receipt"`
	// Sealed is true once the receipt is in the journal, which delivers it from then on.
	Sealed bool `json:"sealed,omitempty"`
}

// jobFile is one file of the result; SentAt is when Core took a streamed one.
type jobFile struct {
	helperFile
	SentAt time.Time `json:"sentAt,omitzero"`
}

// waits reports whether the file still has to be streamed.
func (f *jobFile) waits(now time.Time) bool {
	return f.Stream > 0 && (f.SentAt.IsZero() || now.Sub(f.SentAt) > jobResendAfter)
}

// stay turns the file into one the result names by its place at on this computer.
func (f *jobFile) stay(at string) {
	f.helperFile = helperFile{Name: f.Name, Size: f.Size, KeptAt: at}
	f.SentAt = time.Time{}
}

// envelope is what the heartbeat and the receipts of the leg need of its request.
func (d *jobDelivery) envelope() ports.Envelope {
	return ports.Envelope{
		AttemptID: d.Attempt, Fence: d.Fence, LeaseTTL: d.LeaseTTL, Trace: d.Trace,
		Payload: ports.Payload{LoopParent: &orchv1.LoopParent{Job: &orchv1.LoopJob{}}},
	}
}

// jobBook is what one process keeps of the jobs: the roots of the unfinished deliveries by attempt, and those being worked on.
type jobBook struct {
	mu    sync.Mutex
	roots map[string]string
	busy  map[string]bool
	// disk serialises every read and change of the two records.
	disk sync.Mutex
	// clockEvery replaces jobClockEvery in tests.
	clockEvery time.Duration
}

// jobLeg is the job one attempt holds.
type jobLeg struct {
	w    *Worker
	root string
	hold *taskTurn
	// ran is the measured time of the CLI once it ended.
	ran *int64
}

// jobOf returns the leg of the envelope, or nil for every other turn.
func jobOf(env ports.Envelope) *orchv1.LoopJob {
	if env.Payload.LoopParent == nil {
		return nil
	}
	return env.Payload.LoopParent.Job
}

// jobRoot is the kept root of the job of the envelope: the owner, the container and the key name it, so no key of another chat finds it.
func (w *Worker) jobRoot(env ports.Envelope) string {
	return filepath.Join(w.cfg.StateRoot, "sessions", keptRootName(jobRootPrefix, env.Authority.BudgetOwnerID, env.Authority.ContainerID, jobOf(env).Key))
}

// beginJob holds the root of the job for this leg. It returns nil for a turn that is no leg, and a no_send code while another turn may still
// work in the folder or the result of an earlier leg is not out.
func (w *Worker) beginJob(ctx context.Context, env ports.Envelope) (leg *jobLeg, code string) {
	job := jobOf(env)
	if job == nil {
		return nil, ""
	}
	if a := env.Authority; a == nil || a.PersonalHostID == "" || a.PersonalHostID != w.cfg.HostID {
		return nil, "invalid_helper_dispatch"
	}
	root := w.jobRoot(env)
	hold, code := w.takeRoot(ctx, root, env.AttemptID)
	if code != "" {
		return nil, code
	}
	if _, err := os.Lstat(filepath.Join(root, jobDeliveryName)); err == nil {
		hold.finish(true)
		return nil, "task_session_busy"
	}
	err := w.changeJob(root, func(s *jobState) {
		if s.LastSentLeg > job.Shown {
			s.Sent = slices.DeleteFunc(s.Sent, func(sum string) bool { return slices.Contains(s.LastSent, sum) })
			s.LastSent, s.LastSentLeg = nil, 0
		}
		s.Key, s.Leg, s.Done = job.Key, job.Leg, false
		s.Run = &jobRun{Attempt: env.AttemptID, StartedAt: time.Now().UTC()}
	})
	if err != nil {
		w.log.WarnContext(ctx, "job record not written", slog.String("attempt", env.AttemptID), slog.Any("error", withoutPlace(err)))
		hold.finish(true)
		return nil, "task_session_unavailable"
	}
	return &jobLeg{w: w, root: root, hold: hold}, ""
}

// finish lets the root go for the next leg; the mark of this one stays while its end is not proven.
func (l *jobLeg) finish(proven bool) {
	if l != nil {
		l.hold.finish(proven)
	}
}

// clock measures the CLI of the leg until stop is called and keeps the last reading on disk, so a crash or a restart does not lose it.
func (l *jobLeg) clock() (stop func()) {
	if l == nil {
		return func() {}
	}
	started := time.Now()
	mark := func() int64 {
		ran := time.Since(started).Milliseconds()
		err := l.w.changeJob(l.root, func(s *jobState) {
			if s.Run != nil {
				s.Run.RanMS = &ran
			}
		})
		if err != nil {
			l.w.log.Warn("time of a job leg not written", slog.Any("error", withoutPlace(err)))
		}
		return ran
	}
	mark()
	every := l.w.jobs.clockEvery
	if every <= 0 {
		every = jobClockEvery
	}
	done, ended := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(ended)
		t := time.NewTicker(every)
		defer t.Stop()
		for {
			select {
			case <-done:
				return
			case <-t.C:
				mark()
			}
		}
	}()
	return func() {
		close(done)
		<-ended
		ran := mark()
		l.ran = &ran
	}
}

// changeJob reads job.json of the root, applies change and replaces it. A record that cannot be read starts empty: a file may then come
// twice, which is better than a job that cannot go on.
func (w *Worker) changeJob(root string, change func(*jobState)) error {
	w.jobs.disk.Lock()
	defer w.jobs.disk.Unlock()
	var s jobState
	if !readRootJSON(root, jobStateName, maxJobStateBytes, &s) {
		s = jobState{}
	}
	change(&s)
	return writeRootJSON(root, jobStateName, s)
}

// readJob reads job.json of the root.
func (w *Worker) readJob(root string) (s jobState, ok bool) {
	w.jobs.disk.Lock()
	defer w.jobs.disk.Unlock()
	ok = readRootJSON(root, jobStateName, maxJobStateBytes, &s)
	return s, ok
}

// readDelivery reads the unfinished delivery of the root; ok is false when there is none.
func (w *Worker) readDelivery(root string) (d jobDelivery, ok bool) {
	w.jobs.disk.Lock()
	defer w.jobs.disk.Unlock()
	return loadDelivery(root)
}

func loadDelivery(root string) (d jobDelivery, ok bool) {
	ok = readRootJSON(root, jobDeliveryName, maxJobDeliveryBytes, &d) && d.Attempt != "" && d.Fence > 0
	return d, ok
}

// saveDelivery replaces the delivery of the root; one that is over is not written again.
func (w *Worker) saveDelivery(root string, d jobDelivery) error {
	w.jobs.disk.Lock()
	defer w.jobs.disk.Unlock()
	if _, ok := loadDelivery(root); !ok {
		return fs.ErrNotExist
	}
	return writeRootJSON(root, jobDeliveryName, d)
}

// dropDelivery ends the delivery of the root.
func (w *Worker) dropDelivery(root, attemptID string) error {
	w.jobs.disk.Lock()
	err := os.Remove(filepath.Join(root, jobDeliveryName))
	w.jobs.disk.Unlock()
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	w.jobs.mu.Lock()
	delete(w.jobs.roots, attemptID)
	w.jobs.mu.Unlock()
	return nil
}

// trackDelivery makes the periodic pass and the acceptance of the result find the delivery.
func (w *Worker) trackDelivery(root, attemptID string) {
	w.jobs.mu.Lock()
	defer w.jobs.mu.Unlock()
	if w.jobs.roots == nil {
		w.jobs.roots = map[string]string{}
	}
	w.jobs.roots[attemptID] = root
}

// claimDelivery gives the delivery of the root to one caller at a time.
func (w *Worker) claimDelivery(root string) (release func(), ok bool) {
	w.jobs.mu.Lock()
	defer w.jobs.mu.Unlock()
	if w.jobs.busy[root] {
		return nil, false
	}
	if w.jobs.busy == nil {
		w.jobs.busy = map[string]bool{}
	}
	w.jobs.busy[root] = true
	return func() {
		w.jobs.mu.Lock()
		defer w.jobs.mu.Unlock()
		delete(w.jobs.busy, root)
	}, true
}

// finishJob writes the finished result of the leg down and starts to deliver it. From here the work is over, whatever becomes of the
// connection: what does not leave now is sent by [Worker.deliverJobsPeriodically], also after a restart of the program.
func (w *Worker) finishJob(ctx context.Context, a *attempt, receipt resultReceipt) {
	d := jobDelivery{
		Attempt: a.env.AttemptID, Fence: a.env.Fence, LeaseTTL: a.env.LeaseTTL, Trace: a.trace, Seq: a.seq,
		ComputedAt: time.Now().UTC(),
	}
	var files []helperFile
	if len(receipt.Files) > 0 {
		if err := json.Unmarshal(receipt.Files, &files); err != nil {
			w.log.ErrorContext(ctx, "files of a job result not read", slog.String("attempt", d.Attempt), slog.Any("error", err))
		}
	}
	for _, f := range files {
		d.Files = append(d.Files, jobFile{helperFile: f})
	}
	receipt.Files, receipt.RanMS = nil, a.job.ran
	d.Receipt = receipt
	if w.protectedOutput(d) {
		_ = a.send(ctx, orch.ReceiptError, failure{Code: "executor_error", Message: "protected output"})
		return
	}
	w.jobs.disk.Lock()
	err := writeRootJSON(a.job.root, jobDeliveryName, d)
	w.jobs.disk.Unlock()
	if err != nil {
		// Without the record a crash would repeat the work; the receipt itself could not be journaled on such a disk either.
		w.log.ErrorContext(ctx, "result of a job leg not written", slog.String("attempt", d.Attempt), slog.Any("error", withoutPlace(err)))
		return
	}
	w.trackDelivery(a.job.root, d.Attempt)
	w.deliverJob(ctx, a.job.root)
}

// deliverJobsPeriodically tries every unfinished delivery again until ctx ends, the ones an earlier process left first.
func (w *Worker) deliverJobsPeriodically(ctx context.Context) {
	if w.cfg.StateRoot == "" {
		return
	}
	var wg sync.WaitGroup
	defer wg.Wait()
	t := time.NewTicker(jobDeliverEvery)
	defer t.Stop()
	for {
		w.jobs.mu.Lock()
		roots := make([]string, 0, len(w.jobs.roots))
		for _, root := range w.jobs.roots {
			roots = append(roots, root)
		}
		w.jobs.mu.Unlock()
		for _, root := range roots {
			wg.Go(func() { w.deliverJob(ctx, root) })
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// loadDeliveries finds the deliveries an earlier process left. It runs before any receipt is replayed.
func (w *Worker) loadDeliveries() {
	for _, root := range jobRoots(w.cfg.StateRoot) {
		if d, ok := w.readDelivery(root); ok {
			w.trackDelivery(root, d.Attempt)
		}
	}
}

// jobRoots lists the roots of the jobs under the state directory.
func jobRoots(stateRoot string) []string {
	sessions := filepath.Join(stateRoot, "sessions")
	entries, err := os.ReadDir(sessions)
	if err != nil {
		return nil
	}
	var roots []string
	for _, e := range entries {
		if e.IsDir() && strings.HasPrefix(e.Name(), jobRootPrefix) {
			roots = append(roots, filepath.Join(sessions, e.Name()))
		}
	}
	return roots
}

// deliverJob makes one try to finish the delivery of the root: the files that wait go to Core under the renewed lease of the leg, and the
// result follows once each of them is there or stays on this computer for good.
func (w *Worker) deliverJob(ctx context.Context, root string) {
	release, ok := w.claimDelivery(root)
	if !ok {
		return
	}
	defer release()
	d, ok := w.readDelivery(root)
	if !ok || d.Sealed {
		return
	}
	if w.protectedOutput(d) {
		if err := w.deliveryAttempt(d).send(ctx, orch.ReceiptError, failure{Code: "executor_error", RanMS: d.Receipt.RanMS, ReadForeign: new(true)}); err == nil {
			// A safe terminal receipt is durable now, even while the server is offline.
			if err := w.dropDelivery(root, d.Attempt); err != nil {
				w.log.WarnContext(ctx, "protected job delivery not removed", slog.Any("error", withoutPlace(err)))
			}
		}
		return
	}
	now := time.Now()
	if slices.ContainsFunc(d.Files, func(f jobFile) bool { return f.waits(now) }) && !w.sendJobFiles(ctx, root, &d) {
		return
	}
	files := make([]helperFile, 0, len(d.Files))
	for _, f := range d.Files {
		files = append(files, f.helperFile)
	}
	receipt := d.Receipt
	raw, err := json.Marshal(files)
	if err != nil {
		w.log.ErrorContext(ctx, "files of a job result not encoded", slog.String("attempt", d.Attempt), slog.Any("error", err))
		return
	}
	receipt.Files = raw
	// The same receipt of an earlier try that ended before the mark below is not a second one for the journal.
	err = w.deliveryAttempt(d).send(ctx, orch.ReceiptResult, receipt)
	if err != nil && !errors.Is(err, orch.ErrIdempotencyConflict) {
		return
	}
	d.Sealed = true
	if err := w.saveDelivery(root, d); err != nil && !errors.Is(err, fs.ErrNotExist) {
		w.log.WarnContext(ctx, "delivery of a job result not marked", slog.String("attempt", d.Attempt), slog.Any("error", withoutPlace(err)))
	}
}

// deliveryAttempt is the attempt of the leg as far as its last receipt needs it.
func (w *Worker) deliveryAttempt(d jobDelivery) *attempt {
	return &attempt{w: w, env: d.envelope(), seq: d.Seq, trace: d.Trace}
}

// sendJobFiles streams what waits. It reports true when nothing waits any more, and false when the try is over: the connection is down, or
// the leg was stopped or replaced, and then the delivery is over too.
func (w *Worker) sendJobFiles(ctx context.Context, root string, d *jobDelivery) (settled bool) {
	save := func() bool {
		err := w.saveDelivery(root, *d)
		if err != nil {
			w.log.WarnContext(ctx, "delivery of a job result not written", slog.String("attempt", d.Attempt), slog.Any("error", withoutPlace(err)))
		}
		return err == nil
	}
	if time.Since(d.ComputedAt) > jobDeliverFor || w.cfg.WorkFiles == nil {
		d.staysHere()
		return save()
	}
	env := d.envelope()
	stopNow, err := w.link.Heartbeat(ctx, d.Attempt, d.Fence)
	switch {
	case errors.Is(err, orch.ErrLeaseLost):
		over := w.refusedAgain(d)
		return save() && over
	case errors.Is(err, orch.ErrStaleFence), errors.Is(err, orch.ErrNotFound):
		return w.endDelivery(ctx, root, *d, orch.ErrStaleFence)
	case err != nil:
		return false
	case stopNow:
		return w.endDelivery(ctx, root, *d, errCancelRequested)
	}
	turnCtx, cancel := context.WithCancelCause(ctx)
	stop := make(chan struct{})
	var beat sync.WaitGroup
	beat.Go(func() { w.heartbeat(turnCtx, env, cancel, stop) })
	defer func() {
		close(stop)
		cancel(nil)
		beat.Wait()
	}()
	for i := range d.Files {
		f := &d.Files[i]
		if !f.waits(time.Now()) {
			continue
		}
		body, at := openJobFile(root, f)
		if body != nil && w.Protected != nil && w.Protected.Active() {
			unsafe := w.Protected.Unsafe(contextReader{turnCtx, body})
			if _, err := body.Seek(0, 0); unsafe || err != nil {
				_ = body.Close()
				body = nil
			}
		}
		if body == nil {
			f.stay(at)
			if !save() {
				return false
			}
			continue
		}
		err := w.cfg.WorkFiles.SendHelper(turnCtx, d.Attempt, d.Fence, f.Stream-1, f.Name, body, f.Size, f.SHA256)
		_ = body.Close()
		cause := context.Cause(turnCtx)
		switch {
		case err == nil:
			f.SentAt, d.Refused = time.Now().UTC(), 0
		case errors.Is(cause, errCancelRequested), errors.Is(cause, orch.ErrStaleFence):
			return w.endDelivery(ctx, root, *d, cause)
		case ctx.Err() != nil || transient(err):
			return false
		case fileRefused(err):
			f.stay(f.CopyAt)
		case !w.refusedAgain(d):
			save()
			return false
		}
		if !save() {
			return false
		}
	}
	return true
}

// staysHere gives up every file that waits: the result names the place of its copy.
func (d *jobDelivery) staysHere() {
	for i := range d.Files {
		if f := &d.Files[i]; f.waits(time.Now()) {
			f.stay(f.CopyAt)
		}
	}
}

// refusedAgain counts one more answer that did not know the leg or its file and gives the files up at the last allowed one: the
// server may have lost the leg, and the report must not wait for it forever.
func (w *Worker) refusedAgain(d *jobDelivery) (over bool) {
	d.Refused++
	if d.Refused < jobRefusedMax {
		return false
	}
	w.log.Warn("files of a job stay on this computer: the server does not know its run", slog.String("attempt", d.Attempt))
	d.staysHere()
	return true
}

// fileRefused reports a refusal of the file itself, which no repeat can change.
func fileRefused(err error) bool {
	switch wire.CodeOf(err) {
	case workfilesv1.CodeConflict, workfilesv1.CodeMismatch, workfilesv1.CodeTooLarge, workfilesv1.CodeLimit, workfilesv1.CodeUnsupportedType, wire.CodeInvalidRequest:
		return true
	}
	return errors.Is(err, errHelperStreamUnsupported)
}

// openJobFile opens the bytes the file was recorded with: its kept copy, or the file still in the out folder when the copy went. A file whose
// bytes are gone is nil, with the place the owner may look at.
func openJobFile(root string, f *jobFile) (body *os.File, at string) {
	left := filepath.Join(root, helperFilesDir, loopv1.HelperFilesFolder, f.Name)
	for _, place := range []string{f.CopyAt, left} {
		dir, err := os.OpenRoot(filepath.Dir(place))
		if err != nil {
			continue
		}
		name := filepath.Base(place)
		if info, err := dir.Lstat(name); err == nil && info.Mode().IsRegular() && info.Size() == f.Size {
			if sum, err := fileDigest(context.Background(), dir, name, info); err == nil && sum == f.SHA256 {
				body, _ = openSame(dir, name, info)
			}
		}
		_ = dir.Close()
		if body != nil {
			return body, place
		}
	}
	return nil, left
}

// endDelivery ends a delivery the server no longer wants: a stopped leg reports that it was stopped, and one that was replaced reports nothing.
func (w *Worker) endDelivery(ctx context.Context, root string, d jobDelivery, cause error) (settled bool) {
	if errors.Is(cause, errCancelRequested) {
		if err := w.deliveryAttempt(d).send(ctx, orch.ReceiptCancelled, failure{Code: "cancelled", RanMS: d.Receipt.RanMS}); err != nil {
			return false
		}
	}
	if err := w.dropDelivery(root, d.Attempt); err != nil {
		w.log.WarnContext(ctx, "delivery of a job result not ended", slog.String("attempt", d.Attempt), slog.Any("error", withoutPlace(err)))
	}
	return false
}

// settleJob ends the delivery of the attempt once the server answered its result. Only a result the server took makes its files sent: until
// then the same bytes are sent again.
func (w *Worker) settleJob(attemptID string, taken bool) error {
	w.jobs.mu.Lock()
	root := w.jobs.roots[attemptID]
	w.jobs.mu.Unlock()
	if root == "" {
		return nil
	}
	d, ok := w.readDelivery(root)
	if ok && taken && d.Attempt == attemptID {
		err := w.changeJob(root, func(s *jobState) {
			s.Done, s.LastSent, s.LastSentLeg = true, nil, s.Leg
			for _, f := range d.Files {
				sum := f.SHA256
				if len(f.Data) > 0 {
					sum = digestHex(f.Data)
				} else if f.Stream == 0 {
					continue // it stays on the computer
				}
				if !slices.Contains(s.Sent, sum) {
					s.LastSent = addDigest(s.LastSent, sum)
				}
				s.Sent = addDigest(s.Sent, sum)
			}
		})
		if err != nil {
			return err
		}
	}
	return w.dropDelivery(root, attemptID)
}

// addDigest adds a digest the list does not have.
func addDigest(list []string, sum string) []string {
	if slices.Contains(list, sum) {
		return list
	}
	return append(list, sum)
}

// JobProofs is the journal as the proof of interrupted turns reads it on a computer that runs jobs (D-238). The leg whose finished result
// waits on disk is not lost, so it is not proven gone: its result is delivered instead. The proof of any other leg carries how long its CLI
// worked before the program stopped.
type JobProofs struct {
	ports.TurnProofJournal
	// GoneAfter is TurnGone with the measured time of the CLI (adapters/hostjournal).
	GoneAfter func(ctx context.Context, attemptID string, fence int64, ran time.Duration) error
	StateRoot string
}

// ProvableTurns lists the turns of the journal except the legs whose result waits for its delivery.
func (p JobProofs) ProvableTurns(ctx context.Context) ([]ports.ProvableTurn, error) {
	turns, err := p.TurnProofJournal.ProvableTurns(ctx)
	if err != nil || len(turns) == 0 {
		return turns, err
	}
	waits := map[string]bool{}
	for _, root := range jobRoots(p.StateRoot) {
		if d, ok := loadDelivery(root); ok {
			waits[d.Attempt] = true
		}
	}
	return slices.DeleteFunc(turns, func(t ports.ProvableTurn) bool { return waits[t.AttemptID] }), nil
}

// TurnGone records the end of the turn, for a leg with the last reading of its clock.
func (p JobProofs) TurnGone(ctx context.Context, attemptID string, fence int64) error {
	for _, root := range jobRoots(p.StateRoot) {
		var s jobState
		if readRootJSON(root, jobStateName, maxJobStateBytes, &s) && s.Run != nil && s.Run.Attempt == attemptID && s.Run.RanMS != nil {
			return p.GoneAfter(ctx, attemptID, fence, time.Duration(*s.Run.RanMS)*time.Millisecond)
		}
	}
	return p.TurnProofJournal.TurnGone(ctx, attemptID, fence)
}
