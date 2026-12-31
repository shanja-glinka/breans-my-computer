package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/app/personalupdate"
	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/personalrelease"
	"github.com/shanja-glinka/agent-threads/services/main/internal/platform/config"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workfilesv1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workskillv1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workv1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/workapi"
)

// workCoreFlag is the argument that bin/breans (release/breans.sh, run by the shim) passes to the worker when the owner
// turned Work on for this computer (breans work on, IMPL-067 B5c). Without it the worker starts no work core, as
// before.
const workCoreFlag = "-workcore"

// workCoopFlag is the argument that bin/breans passes beside workCoreFlag when the owner turned Work on: this computer
// is ready to run Work with the cooperation (R-008). It counts only beside workCoreFlag, and the host announces work_coop_v1
// only while the work core it supervises is verified and live; the emergency switch of Core and the switch of one work still decide whether a work cooperates. HOST_WORK_COOP_ENABLED
// gives the same readiness to a stand.
const workCoopFlag = "-workcoop"

// workCoopRequested reports whether the arguments of the worker ask it to be ready for the cooperation.
func workCoopRequested(args []string) bool {
	for _, a := range args {
		if a == workCoopFlag || a == "-"+workCoopFlag {
			return true
		}
	}
	return false
}

// workCoreName is the plain name of the work core program in a version directory, beside hostworker.
const workCoreName = "workcore"

// workCoreSuperviseLock is the lock file in the work data directory that one supervising worker holds for its whole life.
const workCoreSuperviseLock = "workcore-supervise.lock"

// Timings of the supervision. The first restart waits workCoreMinBackoff, each failed start doubles the wait up to
// workCoreMaxBackoff, and a run of workCoreStableAfter or longer starts the count again.
const (
	workCoreMinBackoff     = 2 * time.Second
	workCoreMaxBackoff     = 5 * time.Minute
	workCoreStableAfter    = time.Minute
	workCoreVersionTimeout = 30 * time.Second
	workCoreStopWait       = 10 * time.Second
	// workCoreReadyEvery is how often a running work core is pinged; workCoreReadyTimeout bounds one ping, and
	// workCoreReadyFailures pings in a row without a correct answer take the core off.
	workCoreReadyEvery    = 2 * time.Second
	workCoreReadyTimeout  = 2 * time.Second
	workCoreReadyFailures = 3
)

// workCoreRequested reports whether the arguments of the worker ask it to start the work core beside itself.
func workCoreRequested(args []string) bool {
	for _, a := range args {
		if a == workCoreFlag || a == "-"+workCoreFlag {
			return true
		}
	}
	return false
}

// workCoreSupervisor starts `workcore serve --executor=core` of the release this worker runs from and keeps it running
// (IMPL-067 B5c): it restarts a work core that exits, with a growing pause, and stops it when the worker stops. Nothing of
// the work core runs, not even its version command, before Verify accepted the file against the signed release of the
// worker's version directory, and Verify runs again before every start. It starts nothing when that check refuses the
// file (missing, replaced, a link), when another worker supervises the same data directory, or when the work core answers
// with another release or another protocol; the reason is logged and the worker goes on without Work.
type workCoreSupervisor struct {
	// Verify checks the work core program of the worker's version directory against its signed release and returns its
	// absolute path (personalupdate.VerifyProgram). Only that path is executed.
	Verify func() (string, error)
	// DataDir is the work data directory, the one every worker of this computer denies to model turns
	// (config.LoadWorkCoreDataDir: WORKCORE_DATA_DIR or ~/.breans/workcore); created with mode 0700 when missing.
	DataDir string
	// Release is the release label of the worker; a work core of another release is not started. Empty (a build without
	// a label) skips the comparison, the protocol is compared still.
	Release string
	// Env is the whole environment of the work core; nothing else of the worker's environment reaches it.
	Env []string
	// Inherit, when set, gives each start of the work core its inherited descriptors (fd 3 onward) and the environment
	// that names them: the secret of the local Work lane (IMPL-083 phase 4 §4.2). release closes the worker's copies after the
	// start. Nil inherits nothing.
	Inherit func() (files []*os.File, env []string, release func(), err error)
	// Output receives the output of the work core: the log of the worker.
	Output io.Writer
	// Logger receives the decisions of the supervision.
	Logger *slog.Logger
	// MinBackoff, MaxBackoff and StableAfter shape the restarts; zero values take the defaults above.
	MinBackoff, MaxBackoff, StableAfter time.Duration
	// StopWait is how long a stopping work core may take after SIGTERM before it is killed.
	StopWait time.Duration
	// Pause waits d or until ctx ends, and reports whether the wait completed; nil uses a timer. Tests record the pauses.
	Pause func(ctx context.Context, d time.Duration) bool
	// Ready asks the running work core whether it serves requests and reports whether a correct answer came before ctx ended;
	// nil sends the ping of the work protocol (workapi.OpPing) on its socket in DataDir. ReadyEvery is how often it is asked,
	// ReadyTimeout bounds one ask, and ReadyFailures is how many asks in a row may fail before the core stops counting as
	// live; zero values take the defaults above.
	Ready         func(ctx context.Context) bool
	ReadyEvery    time.Duration
	ReadyTimeout  time.Duration
	ReadyFailures int

	// failures counts the asks in a row that got no correct answer; only the watching goroutine touches it.
	failures int

	// live is true only while a verified work core process runs and answers (IMPL-067 B5c-2): the worker announces
	// work_core_v1 by it and takes the announcement back when it turns false.
	live atomic.Bool
	// files is true when the work core program that passed the check names work_files_v1 among its features: it takes the files of a
	// message. The worker announces the capability only with it (IMPL-071 P7, stage 4).
	files atomic.Bool
	// reply is true when the work core program that passed the check names work_reply_v1: it takes the reply block of a message and
	// shows it to the agent. The worker announces the capability only with it (IMPL-071 P8, D-145).
	reply              atomic.Bool
	dueDuty            atomic.Bool
	nativeDutyFence    atomic.Bool
	nativeCoordination atomic.Bool
	sourceSheet        atomic.Bool
	// imageOutput is true when the verified Work core returns typed image results for role tools; the host announces it only to
	// executors with per-job MCP support.
	imageOutput atomic.Bool
	// imageGeneration is announced only when the verified core supports generation and receives a provider credential.
	imageGeneration       atomic.Bool
	nativeImageGeneration atomic.Bool
	imageConfigured       bool
	// toolTurnDir is true when the verified work core names workskillv1.FeatureToolTurnDirV1: it takes the area of the turn with a
	// call of work_tool, so the worker may send it (D-179 item 3).
	toolTurnDir      atomic.Bool
	projectWorkspace atomic.Bool
}

// ProjectWorkspace reports whether the verified core can bind a workspace to a project attempt.
func (s *workCoreSupervisor) ProjectWorkspace() bool {
	return s != nil && s.projectWorkspace.Load()
}

// ToolTurnDir reports whether the verified work core takes the area of the turn with a call of work_tool; false before the first
// check, for a core that does not name the feature and for a nil supervisor.
func (s *workCoreSupervisor) ToolTurnDir() bool {
	return s != nil && s.toolTurnDir.Load()
}

// DueDuty reports whether the verified Work core supports managed scheduled duties.
func (s *workCoreSupervisor) DueDuty() bool {
	return s != nil && s.dueDuty.Load()
}

// NativeDutyFence reports whether the verified Work core enforces native duty deadlines.
func (s *workCoreSupervisor) NativeDutyFence() bool {
	return s != nil && s.nativeDutyFence.Load()
}

// NativeCoordination reports whether the verified Work core supports native delegation.
func (s *workCoreSupervisor) NativeCoordination() bool {
	return s != nil && s.nativeCoordination.Load()
}

// SourceSheet reports whether the verified Work core records form-answer provenance.
func (s *workCoreSupervisor) SourceSheet() bool {
	return s != nil && s.sourceSheet.Load()
}

// Reply reports whether the verified work core of this worker takes the reply block of a message; false before the first check, for a
// core that does not name the feature and for a nil supervisor.
func (s *workCoreSupervisor) Reply() bool {
	return s != nil && s.reply.Load()
}

// ImageOutput reports whether the verified Work core supports typed images returned by a role tool.
func (s *workCoreSupervisor) ImageOutput() bool {
	return s != nil && s.imageOutput.Load()
}

// ImageGeneration reports whether the verified Work core supports its configured image provider.
func (s *workCoreSupervisor) ImageGeneration() bool {
	return s != nil && s.imageGeneration.Load()
}

// NativeImageGeneration reports whether the verified core accepts the native host image callback.
func (s *workCoreSupervisor) NativeImageGeneration() bool {
	return s != nil && s.nativeImageGeneration.Load()
}

// Files reports whether the verified work core of this worker takes the files of a message. It is false before the first check, for a
// work core that does not name the feature, and for a nil supervisor.
func (s *workCoreSupervisor) Files() bool {
	return s != nil && s.files.Load()
}

// Live reports whether the work core of this worker runs and answers now. It is false before the first start, between
// restarts, after the check refused the file and once the supervision ended. A nil supervisor (Work turned on, but no
// work core could be set up) is never live.
func (s *workCoreSupervisor) Live() bool {
	return s != nil && s.live.Load()
}

// answers asks the work core for a correct answer of its protocol (workapi.OpPing) within ReadyTimeout and ctx. A socket
// that merely accepts a connection while the core does not serve, a stale socket file of a dead core, a malformed answer and
// a refusal are all no answer.
func (s *workCoreSupervisor) answers(ctx context.Context) bool {
	if s.Ready != nil {
		return s.Ready(ctx)
	}
	return workapi.NewClient(filepath.Join(s.DataDir, workSocketName), orDuration(s.ReadyTimeout, workCoreReadyTimeout)).Ping(ctx) == nil
}

// observe records the outcome of one ask: an answer makes the core live and clears the failures; a failure counts, and the
// core stops counting as live once ReadyFailures asks in a row failed (a core that never answered is not live either).
func (s *workCoreSupervisor) observe(ok bool) {
	if ok {
		s.failures = 0
		s.live.Store(true)
		return
	}
	s.failures++
	if s.failures >= s.readyFailures() {
		s.live.Store(false)
	}
}

func (s *workCoreSupervisor) readyFailures() int {
	if s.ReadyFailures > 0 {
		return s.ReadyFailures
	}
	return workCoreReadyFailures
}

// watchReady asks the running work core every ReadyEvery until done is closed, then clears live. An ask in flight ends with
// done, so stopping never waits for the timeout.
func (s *workCoreSupervisor) watchReady(done <-chan struct{}) {
	defer s.live.Store(false)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		select {
		case <-done:
			cancel()
		case <-ctx.Done():
		}
	}()
	s.failures = 0
	t := time.NewTicker(orDuration(s.ReadyEvery, workCoreReadyEvery))
	defer t.Stop()
	for {
		if ok := s.answers(ctx); ctx.Err() == nil {
			s.observe(ok)
		}
		select {
		case <-done:
			return
		case <-t.C:
		}
	}
}

// Run supervises the work core until ctx ends. It returns at once, with the reason logged, when the work core cannot be
// started at all; a work core that runs is stopped before Run returns.
func (s *workCoreSupervisor) Run(ctx context.Context) {
	defer s.live.Store(false)
	if _, err := s.Verify(); err != nil {
		s.Logger.WarnContext(ctx, "work core is not started; Work is off on this computer", slog.String("reason", err.Error()))
		return
	}
	if err := prepareWorkDataDir(s.DataDir); err != nil {
		s.Logger.WarnContext(ctx, "work core is not started; Work is off on this computer", slog.String("reason", err.Error()))
		return
	}
	lock, held, err := lockFile(filepath.Join(s.DataDir, workCoreSuperviseLock))
	if err != nil {
		s.Logger.WarnContext(ctx, "work core is not started; Work is off on this computer", slog.String("reason", err.Error()))
		return
	}
	if !held {
		s.Logger.WarnContext(ctx, "work core is not started: another worker of this computer supervises it", slog.String("data", s.DataDir))
		return
	}
	defer func() { _ = unlockFile(lock) }()
	backoff := s.minBackoff()
	for {
		err := s.checkVersion(ctx)
		if err == nil {
			break
		}
		if !errors.Is(err, errWorkCoreSilent) {
			s.Logger.WarnContext(ctx, "work core is not started; Work is off on this computer", slog.String("reason", err.Error()))
			return
		}
		// A computer that stood still for a moment is no reason to leave Work off until the next restart.
		s.Logger.WarnContext(ctx, "work core did not answer in time; it is asked again", slog.Duration("again_in", backoff))
		if !s.pause(ctx, backoff) {
			return
		}
		backoff = min(2*backoff, s.maxBackoff())
	}
	backoff = s.minBackoff()
	for ctx.Err() == nil {
		// The file is checked again right before each start: a work core replaced since the last start never runs.
		binary, err := s.Verify()
		if err != nil {
			s.Logger.WarnContext(ctx, "work core is not started again; Work is off on this computer", slog.String("reason", err.Error()))
			return
		}
		started := time.Now()
		code, err := s.runOnce(ctx, binary)
		if ctx.Err() != nil {
			return
		}
		ran := time.Since(started)
		if ran >= s.stableAfter() {
			backoff = s.minBackoff()
		}
		attrs := []any{slog.Int("exit", code), slog.Duration("ran", ran), slog.Duration("restart_in", backoff)}
		if err != nil {
			attrs = append(attrs, slog.String("error", err.Error()))
		}
		s.Logger.WarnContext(ctx, "work core stopped; it is started again", attrs...)
		if !s.pause(ctx, backoff) {
			return
		}
		backoff = min(2*backoff, s.maxBackoff())
	}
}

// verifyWorkCore checks the work core of an installed version against the signed release of that version
// (personalupdate.VerifyProgram) and returns its path. A version without the file says where the work core comes from: a
// release installed by an older program has none until the next release, or until the install command runs again.
func verifyWorkCore(l personalupdate.Layout, keys personalrelease.KeySet, version string) (string, error) {
	path, err := personalupdate.VerifyProgram(l, keys, version, workCoreName)
	if err == nil {
		return path, nil
	}
	if _, statErr := os.Lstat(filepath.Join(l.Versions(), version, workCoreName)); errors.Is(statErr, fs.ErrNotExist) {
		return "", fmt.Errorf("the version %s has no %s; it comes with the next release, or at once with the install command run again", version, workCoreName)
	}
	if errors.Is(err, personalupdate.ErrDamaged) || errors.Is(err, personalupdate.ErrLink) {
		return "", fmt.Errorf("%w; it is not run: stop the worker, move versions/%s out of versions/ and run the install command again", err, version)
	}
	return "", err
}

// prepareWorkDataDir creates the work data directory with mode 0700 when it is missing and refuses one that is not a
// directory of its own or that other users can reach. The work core makes the same check; this one runs before any lock
// file is written into the directory.
func prepareWorkDataDir(dir string) error {
	if !filepath.IsAbs(dir) {
		return fmt.Errorf("the work data directory %q is not absolute", dir)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("create the work data directory: %w", err)
	}
	info, err := os.Lstat(dir)
	if err != nil {
		return fmt.Errorf("inspect the work data directory: %w", err)
	}
	if !info.IsDir() {
		return fmt.Errorf("the work data directory %s is not a directory", dir)
	}
	if perm := info.Mode().Perm(); perm&0o077 != 0 {
		return fmt.Errorf("the work data directory %s has mode %o; other users must not reach it (chmod 700)", dir, perm)
	}
	return nil
}

// versionAnswer is what `workcore version` prints (cmd/workcore printVersion).
type versionAnswer struct {
	Release  string   `json:"release"`
	Protocol int      `json:"protocol"`
	Features []string `json:"features,omitempty"`
}

// errWorkCoreSilent reports a work core that did not name its version in time.
var errWorkCoreSilent = errors.New("the work core did not answer in time")

// checkVersion asks the work core program for its release and protocol and refuses one that does not belong to this
// worker: another local protocol than the worker's socket client speaks (workv1.Version), or another release label.
func (s *workCoreSupervisor) checkVersion(ctx context.Context) error {
	binary, err := s.Verify()
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, workCoreVersionTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, binary, "version") //nolint:gosec // the work core of this worker's own version directory
	cmd.Env = s.Env
	var out bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = s.Output
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return errors.Join(errWorkCoreSilent, err)
		}
		return fmt.Errorf("%s version: %w (a work core older than this worker, or a damaged release)", workCoreName, err)
	}
	var answer versionAnswer
	if err := json.Unmarshal(bytes.TrimSpace(out.Bytes()), &answer); err != nil {
		return fmt.Errorf("%s version: the answer is not readable: %w", workCoreName, err)
	}
	if answer.Protocol != workv1.Version {
		return fmt.Errorf("the work core speaks protocol %d and this worker %d; the release is not consistent", answer.Protocol, workv1.Version)
	}
	if s.Release != "" && answer.Release != s.Release {
		return fmt.Errorf("the work core is of release %q and this worker of %q; the release is not consistent", answer.Release, s.Release)
	}
	s.files.Store(slices.Contains(answer.Features, workfilesv1.CapabilityWorkFilesV1))
	s.reply.Store(slices.Contains(answer.Features, workbridgev1.CapabilityWorkReplyV1))
	s.dueDuty.Store(slices.Contains(answer.Features, workbridgev1.CapabilityWorkDueDutyV1))
	s.nativeDutyFence.Store(slices.Contains(answer.Features, workbridgev1.CapabilityWorkNativeDutyFenceV1))
	s.nativeCoordination.Store(slices.Contains(answer.Features, workbridgev1.CapabilityWorkNativeCoordinationV1))
	s.sourceSheet.Store(slices.Contains(answer.Features, workbridgev1.CapabilityWorkSourceSheetV1))
	s.imageOutput.Store(slices.Contains(answer.Features, workbridgev1.CapabilityWorkRoleImageOutputV1))
	s.imageGeneration.Store(s.imageConfigured && slices.Contains(answer.Features, workbridgev1.CapabilityWorkImageGenerationV1))
	s.nativeImageGeneration.Store(slices.Contains(answer.Features, workskillv1.FeatureNativeImageV1))
	s.toolTurnDir.Store(slices.Contains(answer.Features, workskillv1.FeatureToolTurnDirV1))
	s.projectWorkspace.Store(slices.Contains(answer.Features, workskillv1.FeatureProjectWorkspaceV1))
	return nil
}

// runOnce starts the work core and waits until it exits or ctx ends; then it asks it to stop (SIGTERM) and kills it
// after StopWait. It returns the exit code of the process (-1 when it did not start or was killed by a signal).
func (s *workCoreSupervisor) runOnce(ctx context.Context, binary string) (int, error) {
	cmd := exec.Command(binary, "serve", "--executor=core") //nolint:noctx // the verified work core of this worker's own version directory; it is stopped by signal below, not by a context kill
	cmd.Env = s.Env
	cmd.Dir = s.DataDir
	cmd.Stdout = s.Output
	cmd.Stderr = s.Output
	release := func() {}
	if s.Inherit != nil {
		files, env, rel, err := s.Inherit()
		if err != nil {
			return -1, fmt.Errorf("inherited descriptors: %w", err)
		}
		cmd.ExtraFiles = files
		cmd.Env = append(append([]string(nil), s.Env...), env...)
		release = rel
	}
	err := cmd.Start()
	release() // the child holds its own copies; the worker's are closed whether the start succeeded or not
	if err != nil {
		return -1, fmt.Errorf("start: %w", err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	// The process is running: it counts as live while it answers, and stops counting the moment it exits or is told to stop.
	exited := make(chan struct{})
	watched := make(chan struct{})
	go func() { defer close(watched); s.watchReady(exited) }()
	stopWatching := sync.OnceFunc(func() { close(exited); <-watched })
	defer stopWatching()
	select {
	case err := <-done:
		stopWatching()
		return exitCode(cmd, err), err
	case <-ctx.Done():
	}
	stopWatching() // a core that is being stopped no longer counts as live
	_ = cmd.Process.Signal(syscall.SIGTERM)
	timer := time.NewTimer(orDuration(s.StopWait, workCoreStopWait))
	defer timer.Stop()
	select {
	case err := <-done:
		return exitCode(cmd, err), err
	case <-timer.C:
	}
	_ = cmd.Process.Kill()
	err = <-done
	return exitCode(cmd, err), err
}

// configureImageProvider adds a fresh descriptor to each verified Work core start. The descriptor
// number follows any other inherited Work core descriptors, and only its number reaches the environment.
func (s *workCoreSupervisor) configureImageProvider(key string) {
	if key == "" {
		return
	}
	s.imageConfigured = true
	prior := s.Inherit
	s.Inherit = func() ([]*os.File, []string, func(), error) {
		var files []*os.File
		var env []string
		var err error
		releasePrior := func() {}
		if prior != nil {
			files, env, releasePrior, err = prior()
			if err != nil {
				return nil, nil, nil, err
			}
		}
		r, w, err := os.Pipe()
		if err != nil {
			releasePrior()
			return nil, nil, nil, err
		}
		_, writeErr := io.WriteString(w, key)
		if errors.Join(writeErr, w.Close()) != nil {
			releasePrior()
			_ = r.Close()
			return nil, nil, nil, errors.New("could not pass Work image provider credential")
		}
		env = append(env, fmt.Sprintf("WORKCORE_IMAGE_GENERATION_KEY_FD=%d", 3+len(files)))
		return append(files, r), env, func() {
			releasePrior()
			_ = r.Close()
		}, nil
	}
}

// exitCode returns the exit code of a finished command, or -1 when it ended by a signal or never ran.
func exitCode(cmd *exec.Cmd, err error) int {
	if cmd.ProcessState != nil {
		return cmd.ProcessState.ExitCode()
	}
	if err != nil {
		return -1
	}
	return 0
}

// pause waits d or until ctx ends.
func (s *workCoreSupervisor) pause(ctx context.Context, d time.Duration) bool {
	if s.Pause != nil {
		return s.Pause(ctx, d)
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

func (s *workCoreSupervisor) minBackoff() time.Duration {
	return orDuration(s.MinBackoff, workCoreMinBackoff)
}

func (s *workCoreSupervisor) maxBackoff() time.Duration {
	return orDuration(s.MaxBackoff, workCoreMaxBackoff)
}

func (s *workCoreSupervisor) stableAfter() time.Duration {
	return orDuration(s.StableAfter, workCoreStableAfter)
}

// orDuration returns d, or the fallback when d is not positive.
func orDuration(d, fallback time.Duration) time.Duration {
	if d > 0 {
		return d
	}
	return fallback
}

// lockFile takes an exclusive, non-blocking flock on path. It reports false when another process holds it.
func lockFile(path string) (*os.File, bool, error) {
	f, err := os.OpenFile(filepath.Clean(path), os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return nil, false, fmt.Errorf("open %s: %w", filepath.Base(path), err)
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		closeErr := f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, false, closeErr
		}
		return nil, false, errors.Join(fmt.Errorf("lock %s: %w", filepath.Base(path), err), closeErr)
	}
	return f, true, nil
}

// unlockFile releases the flock of f and closes it.
func unlockFile(f *os.File) error {
	return errors.Join(syscall.Flock(int(f.Fd()), syscall.LOCK_UN), f.Close())
}

// workCoreEnv is the whole environment of the work core of a personal worker: its data directory, the identity and the
// sealed key references of this host that `serve --executor=core` signs with (config.WorkCoreConfig.ValidateBridge), and
// the path, home and temporary directory. Device mode passes no keys.
func workCoreEnv(cfg config.HostWorkerConfig, dataDir string) []string {
	env := []string{
		"PATH=" + os.Getenv("PATH"), "LANG=C.UTF-8",
		"WORKCORE_DATA_DIR=" + dataDir,
		"HOST_ID=" + cfg.HostID, "HOST_ORCH_URL=" + cfg.OrchURL, "HOST_PERSONAL_KEY_ROOT=" + cfg.PersonalKeyRoot,
		"HOST_PROVIDER_VAULT_KEY_ID=" + cfg.VaultKeyID,
	}
	if cfg.VaultKeyID == config.DeviceVaultID {
		for _, name := range []string{"DBUS_SESSION_BUS_ADDRESS", "XDG_RUNTIME_DIR"} {
			if value := os.Getenv(name); value != "" {
				env = append(env, name+"="+value)
			}
		}
	} else {
		env = append(env, "HOST_PROVIDER_VAULT_KEY="+cfg.VaultKey)
	}
	if cfg.VaultPreviousKeys != "" && cfg.VaultKeyID != config.DeviceVaultID {
		env = append(env, "HOST_PROVIDER_VAULT_PREVIOUS_KEYS="+cfg.VaultPreviousKeys)
	}
	for _, name := range []string{"HOME", "TMPDIR", "USER", "LOGNAME"} {
		if v := os.Getenv(name); v != "" {
			env = append(env, name+"="+v)
		}
	}
	return env
}

// newWorkCoreSupervisor returns the supervisor of the work core beside this worker, or nil with the reason logged when the
// worker cannot run one: only a personal worker that runs from a version directory of the installed program runs a work
// core, the one of that very directory, checked against its signed release with the keys of this build.
func newWorkCoreSupervisor(cfg config.HostWorkerConfig, dataDir string, logger *slog.Logger) *workCoreSupervisor {
	if cfg.PersonalKeyRoot == "" {
		logger.Warn("work core is not started: only the worker of a personal computer runs one")
		return nil
	}
	if dataDir == "" {
		logger.Warn("work core is not started: no work data directory")
		return nil
	}
	if verify, env := standWorkCore(); verify != nil {
		return &workCoreSupervisor{
			Verify: verify, DataDir: dataDir, Release: buildRelease,
			Env: append(workCoreEnv(cfg, dataDir), env...), Output: os.Stderr, Logger: logger, StopWait: cfg.ShutdownTimeout,
		}
	}
	layout, err := resolveLayout("")
	if err != nil {
		logger.Warn("work core is not started: the worker does not run from a version directory", slog.Any("error", err))
		return nil
	}
	// The real path of the worker names its version directory; the work core of that very directory runs, so a switch of
	// current/ never puts a work core of another release beside this worker.
	version, err := runningVersion()
	if err != nil {
		logger.Warn("work core is not started: the worker's own version is not found", slog.Any("error", err))
		return nil
	}
	keys, err := builtinKeys()
	if err != nil {
		logger.Warn("work core is not started: the trusted keys of this build are not readable", slog.Any("error", err))
		return nil
	}
	return &workCoreSupervisor{
		Verify:  func() (string, error) { return verifyWorkCore(layout, keys, version) },
		DataDir: dataDir, Release: buildRelease,
		Env: workCoreEnv(cfg, dataDir), Output: os.Stderr, Logger: logger, StopWait: cfg.ShutdownTimeout,
	}
}
