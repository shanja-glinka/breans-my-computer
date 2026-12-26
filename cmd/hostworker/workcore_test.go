package main

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/app/personalupdate"
	"github.com/shanja-glinka/agent-threads/services/main/internal/platform/config"
)

// fakeWorkCore is a stand-in for the work core program: version prints the file version of its directory; serve records
// the start, its arguments and its environment, and then exits 3, or, when the file hang exists, runs until TERM.
const fakeWorkCore = `#!/bin/sh
d=%q
case "$1" in
  version) echo version >> "$d/ran"; cat "$d/version"; exit 0 ;;
  serve)
    echo "$*" >> "$d/starts"
    env > "$d/env"
    echo $$ > "$d/pid"
    if [ -f "$d/hang" ]; then
      trap 'echo term >> "$d/signals"; exit 0' TERM
      while :; do sleep 0.05; done
    fi
    exit 3 ;;
esac
exit 2
`

// fakeCore is the directory of one fake work core program.
type fakeCore struct {
	t   *testing.T
	dir string
}

// newFakeCore writes the fake program that answers with the release and protocol given.
func newFakeCore(t *testing.T, release string, protocol int) *fakeCore {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, workCoreName), fmt.Appendf(nil, fakeWorkCore, dir), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "version"), fmt.Appendf(nil, `{"release":%q,"protocol":%d}`+"\n", release, protocol), 0o600); err != nil {
		t.Fatal(err)
	}
	return &fakeCore{t: t, dir: dir}
}

func (f *fakeCore) binary() string { return filepath.Join(f.dir, workCoreName) }

func (f *fakeCore) hang() {
	f.t.Helper()
	if err := os.WriteFile(filepath.Join(f.dir, "hang"), nil, 0o600); err != nil {
		f.t.Fatal(err)
	}
}

// lines returns the lines of a file the fake wrote, or none when it is missing.
func (f *fakeCore) lines(name string) []string {
	raw, err := os.ReadFile(filepath.Join(f.dir, name))
	if err != nil {
		return nil
	}
	return strings.Fields(strings.TrimSpace(string(raw)))
}

// supervisor returns a supervisor of the fake core over a fresh data directory, logging into log.
func (f *fakeCore) supervisor(dataDir string, log *bytes.Buffer) *workCoreSupervisor {
	return &workCoreSupervisor{
		Verify: func() (string, error) { return f.binary(), nil }, DataDir: dataDir, Release: "0123456789ab", Env: []string{"PATH=/usr/bin:/bin", "WORKCORE_DATA_DIR=" + dataDir, "MARK=supervised"},
		Output: &bytes.Buffer{}, Logger: slog.New(slog.NewJSONHandler(log, nil)), StopWait: 5 * time.Second,
		MinBackoff: 10 * time.Millisecond, MaxBackoff: 40 * time.Millisecond, StableAfter: time.Hour,
	}
}

// waitFor polls cond until it holds or the deadline passes.
func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// processAlive reports whether pid names a running process.
func processAlive(pid int) bool {
	return syscall.Kill(pid, 0) == nil
}

func TestWorkCoreRequestedOnlyByTheFlag(t *testing.T) {
	if workCoreRequested(nil) || workCoreRequested([]string{"-action", "update"}) {
		t.Fatal("the work core is requested without the flag")
	}
	if !workCoreRequested([]string{"-workcore"}) || !workCoreRequested([]string{"--workcore"}) {
		t.Fatal("the flag does not request the work core")
	}
}

// TestWorkCoreMissingFromTheReleaseLeavesTheWorkerAlone: a release installed by an older program has no work core; the
// check says where it comes from, the supervision returns at once, and nothing is created.
func TestWorkCoreMissingFromTheReleaseLeavesTheWorkerAlone(t *testing.T) {
	l := personalupdate.Layout{Home: t.TempDir()}
	_, err := verifyWorkCore(l, nil, "0123456789ab-5")
	if err == nil || !strings.Contains(err.Error(), "has no workcore; it comes with the next release") {
		t.Fatalf("verifyWorkCore = %v; want the reason", err)
	}
	var log bytes.Buffer
	data := filepath.Join(t.TempDir(), "work")
	s := (&fakeCore{t: t, dir: t.TempDir()}).supervisor(data, &log)
	s.Verify = func() (string, error) { return verifyWorkCore(l, nil, "0123456789ab-5") }
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	s.Run(ctx)
	if ctx.Err() != nil {
		t.Fatal("the supervision waited instead of returning")
	}
	if !strings.Contains(log.String(), "has no workcore") {
		t.Fatalf("log = %s; want the reason", log.String())
	}
	if _, err := os.Stat(data); !os.IsNotExist(err) {
		t.Fatalf("the data directory was created without a work core: %v", err)
	}
}

// TestNothingOfTheWorkCoreRunsBeforeItsCheck (Sol B5c r1 F1): a work core that the check against the signed release
// refuses is not executed at all, not even its version command; the check runs again before every start, so a work core
// replaced after a start is not started again.
func TestNothingOfTheWorkCoreRunsBeforeItsCheck(t *testing.T) {
	core := newFakeCore(t, "0123456789ab", 1)
	var log bytes.Buffer
	s := core.supervisor(filepath.Join(t.TempDir(), "work"), &log)
	s.Verify = func() (string, error) { return "", fmt.Errorf("%w: workcore differs", personalupdate.ErrDamaged) }
	s.Run(context.Background())
	if len(core.lines("ran")) != 0 || len(core.lines("starts")) != 0 {
		t.Fatalf("a refused work core ran: version %v, serve %v", core.lines("ran"), core.lines("starts"))
	}
	if !strings.Contains(log.String(), "workcore differs") {
		t.Fatalf("log = %s; want the reason", log.String())
	}

	// Accepted for the first start (the gate, the version command and the start), refused after it exited.
	checks := 0
	again := core.supervisor(filepath.Join(t.TempDir(), "work"), &log)
	again.Verify = func() (string, error) {
		checks++
		if checks > 3 {
			return "", fmt.Errorf("%w: replaced after the start", personalupdate.ErrDamaged)
		}
		return core.binary(), nil
	}
	again.Pause = func(context.Context, time.Duration) bool { return true }
	again.Run(context.Background())
	if starts := len(core.lines("starts")) / 2; starts != 1 || checks != 4 {
		t.Fatalf("starts = %d, checks = %d; want one start and a check before the second", starts, checks)
	}
	if !strings.Contains(log.String(), "replaced after the start") {
		t.Fatalf("log = %s", log.String())
	}
}

// TestWorkCoreThatExitsIsStartedAgainWithAGrowingPause: each exit is followed by a pause that doubles up to the limit, and
// the work core starts with serve --executor=core and the given environment only.
func TestWorkCoreThatExitsIsStartedAgainWithAGrowingPause(t *testing.T) {
	core := newFakeCore(t, "0123456789ab", 1)
	var log bytes.Buffer
	data := filepath.Join(t.TempDir(), "work")
	s := core.supervisor(data, &log)
	var pauses []time.Duration
	s.Pause = func(_ context.Context, d time.Duration) bool {
		pauses = append(pauses, d)
		return len(pauses) < 4
	}
	s.Run(context.Background())
	want := []time.Duration{10 * time.Millisecond, 20 * time.Millisecond, 40 * time.Millisecond, 40 * time.Millisecond}
	if !slices.Equal(pauses, want) {
		t.Fatalf("pauses = %v, want %v", pauses, want)
	}
	if starts := len(core.lines("starts")) / 2; starts != 4 {
		t.Fatalf("starts = %d, want 4 (%v)", starts, core.lines("starts"))
	}
	if got := core.lines("starts")[:2]; !slices.Equal(got, []string{"serve", "--executor=core"}) {
		t.Fatalf("arguments = %v", got)
	}
	env := core.lines("env")
	if !slices.Contains(env, "MARK=supervised") || !slices.Contains(env, "WORKCORE_DATA_DIR="+data) {
		t.Fatalf("environment = %v; want the given one", env)
	}
	info, err := os.Stat(data)
	if err != nil || info.Mode().Perm() != 0o700 {
		t.Fatalf("data directory: %v, %v; want mode 0700", info, err)
	}
	if !strings.Contains(log.String(), "work core stopped; it is started again") {
		t.Fatalf("log = %s", log.String())
	}
}

// TestWorkCoreThatRanLongEnoughRestartsWithTheShortPause: a run longer than StableAfter starts the pauses from the minimum.
func TestWorkCoreThatRanLongEnoughRestartsWithTheShortPause(t *testing.T) {
	core := newFakeCore(t, "0123456789ab", 1)
	var log bytes.Buffer
	s := core.supervisor(filepath.Join(t.TempDir(), "work"), &log)
	s.StableAfter = time.Nanosecond
	var pauses []time.Duration
	s.Pause = func(_ context.Context, d time.Duration) bool {
		pauses = append(pauses, d)
		return len(pauses) < 3
	}
	s.Run(context.Background())
	if want := []time.Duration{10 * time.Millisecond, 10 * time.Millisecond, 10 * time.Millisecond}; !slices.Equal(pauses, want) {
		t.Fatalf("pauses = %v, want %v", pauses, want)
	}
}

// TestSecondSupervisorStartsNoWorkCoreAndTheFirstStopsWithTheWorker: two workers of one data directory never run two work
// cores; the work core of the first is stopped with SIGTERM when its worker stops.
func TestSecondSupervisorStartsNoWorkCoreAndTheFirstStopsWithTheWorker(t *testing.T) {
	data := filepath.Join(t.TempDir(), "work")
	first := newFakeCore(t, "0123456789ab", 1)
	first.hang()
	var firstLog bytes.Buffer
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		first.supervisor(data, &firstLog).Run(ctx)
		close(done)
	}()
	waitFor(t, "the first work core", func() bool { return len(first.lines("pid")) == 1 })

	second := newFakeCore(t, "0123456789ab", 1)
	var secondLog bytes.Buffer
	secondCtx, secondCancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer secondCancel()
	second.supervisor(data, &secondLog).Run(secondCtx)
	if secondCtx.Err() != nil {
		t.Fatal("the second supervision waited instead of returning")
	}
	if len(second.lines("starts")) != 0 {
		t.Fatal("a second work core was started on the same data directory")
	}
	if !strings.Contains(secondLog.String(), "another worker of this computer supervises it") {
		t.Fatalf("second log = %s", secondLog.String())
	}

	var pid int
	if _, err := fmt.Sscan(first.lines("pid")[0], &pid); err != nil {
		t.Fatal(err)
	}
	cancel()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("the supervision did not stop with the worker")
	}
	if got := first.lines("signals"); !slices.Equal(got, []string{"term"}) {
		t.Fatalf("signals = %v, want one TERM", got)
	}
	waitFor(t, "the work core to end", func() bool { return !processAlive(pid) })
	if len(first.lines("starts")) != 2 {
		t.Fatalf("the stopped work core was started again: %v", first.lines("starts"))
	}
}

// TestWorkCoreOfAnotherReleaseOrProtocolIsNotStarted: a work core that does not belong to the worker's release, or speaks
// another local protocol, is refused before serve; the worker goes on without it.
func TestWorkCoreOfAnotherReleaseOrProtocolIsNotStarted(t *testing.T) {
	cases := map[string]struct {
		release  string
		protocol int
		reason   string
	}{
		"another release":  {"ba9876543210", 1, "is of release"},
		"another protocol": {"0123456789ab", 99, "speaks protocol 99"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			core := newFakeCore(t, c.release, c.protocol)
			var log bytes.Buffer
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			core.supervisor(filepath.Join(t.TempDir(), "work"), &log).Run(ctx)
			if ctx.Err() != nil || len(core.lines("starts")) != 0 {
				t.Fatalf("the work core was started (%v) or the supervision waited", core.lines("starts"))
			}
			if !strings.Contains(log.String(), c.reason) {
				t.Fatalf("log = %s; want %q", log.String(), c.reason)
			}
		})
	}
}

// TestWorkCoreNeedsAPrivateDataDirectory: a data directory that other users can reach is refused before anything starts.
func TestWorkCoreNeedsAPrivateDataDirectory(t *testing.T) {
	core := newFakeCore(t, "0123456789ab", 1)
	data := filepath.Join(t.TempDir(), "work")
	if err := os.Mkdir(data, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(data, 0o755); err != nil {
		t.Fatal(err)
	}
	var log bytes.Buffer
	core.supervisor(data, &log).Run(context.Background())
	if len(core.lines("starts")) != 0 || !strings.Contains(log.String(), "other users must not reach it") {
		t.Fatalf("starts %v, log %s", core.lines("starts"), log.String())
	}
}

// TestWorkCoreEnvironmentHoldsOnlyWhatServeNeeds: the work core gets the host identity and the sealed key references it
// signs with, and no other secret of the worker.
func TestWorkCoreEnvironmentHoldsOnlyWhatServeNeeds(t *testing.T) {
	t.Setenv("HOST_ORCH_KEY", "orch-secret")
	t.Setenv("HOST_ATTACHMENT_FETCH_KEY", "fetch-secret")
	cfg := config.HostWorkerConfig{HostID: "my-computer-ab12cd", OrchURL: "https://orch.example", PersonalKeyRoot: "/home/o/computer/machine", VaultKeyID: "personal", VaultKey: "dmF1bHQ="}
	env := workCoreEnv(cfg, "/home/o/work")
	for _, want := range []string{"WORKCORE_DATA_DIR=/home/o/work", "HOST_ID=my-computer-ab12cd", "HOST_ORCH_URL=https://orch.example", "HOST_PERSONAL_KEY_ROOT=/home/o/computer/machine", "HOST_PROVIDER_VAULT_KEY_ID=personal", "HOST_PROVIDER_VAULT_KEY=dmF1bHQ="} {
		if !slices.Contains(env, want) {
			t.Errorf("environment lacks %s", want)
		}
	}
	for _, e := range env {
		if strings.Contains(e, "orch-secret") || strings.Contains(e, "fetch-secret") || strings.HasPrefix(e, "HOST_PROVIDER_VAULT_PREVIOUS_KEYS=") {
			t.Errorf("environment carries %s", e)
		}
	}
}

// TestWorkCoreIsLiveOnlyWhileItRunsAndAnswers: the worker announces work_core_v1 by Live (IMPL-067 B5c-2). It is false
// before the first start, true while the verified process runs and answers, false while it does not answer, and false again
// once the supervision ended (the worker stopped); a nil supervisor is never live.
func TestWorkCoreIsLiveOnlyWhileItRunsAndAnswers(t *testing.T) {
	var none *workCoreSupervisor
	if none.Live() {
		t.Fatal("a missing supervisor is live")
	}
	core := newFakeCore(t, "0123456789ab", 1)
	core.hang()
	var log bytes.Buffer
	sup := core.supervisor(filepath.Join(t.TempDir(), "work"), &log)
	var answers atomic.Bool
	sup.Ready, sup.ReadyEvery = func(context.Context) bool { return answers.Load() }, 5*time.Millisecond
	if sup.Live() {
		t.Fatal("live before the first start")
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		sup.Run(ctx)
		close(done)
	}()
	waitFor(t, "the work core to start", func() bool { return len(core.lines("pid")) == 1 })
	time.Sleep(40 * time.Millisecond)
	if sup.Live() {
		t.Fatal("live while the running process does not answer")
	}
	answers.Store(true)
	waitFor(t, "live", sup.Live)
	answers.Store(false)
	waitFor(t, "live to end when the core stops answering", func() bool { return !sup.Live() })
	answers.Store(true)
	waitFor(t, "live again", sup.Live)
	cancel()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("the supervision did not stop")
	}
	if sup.Live() {
		t.Fatal("live after the supervision ended")
	}
}

// TestWorkCoreThatExitsIsNotLiveAndOneRefusedByTheCheckIsNeverLive: a core that answers but exits is not live while the
// supervisor waits to start it again, and a core the check refuses is never started and never live.
func TestWorkCoreThatExitsIsNotLiveAndOneRefusedByTheCheckIsNeverLive(t *testing.T) {
	core := newFakeCore(t, "0123456789ab", 1) // exits 3 at once
	var log bytes.Buffer
	sup := core.supervisor(filepath.Join(t.TempDir(), "work"), &log)
	sup.Ready, sup.ReadyEvery = func(context.Context) bool { return true }, time.Hour
	var paused atomic.Bool
	sup.Pause = func(ctx context.Context, _ time.Duration) bool {
		paused.Store(true)
		<-ctx.Done()
		return false
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan struct{})
	go func() {
		sup.Run(ctx)
		close(done)
	}()
	waitFor(t, "the work core to start", func() bool { return len(core.lines("starts")) > 0 })
	waitFor(t, "the pause before the next start", paused.Load)
	if sup.Live() {
		t.Fatal("live between two starts")
	}
	cancel()
	<-done

	refused := newFakeCore(t, "0123456789ab", 1)
	refusing := refused.supervisor(filepath.Join(t.TempDir(), "work"), &log)
	refusing.Verify = func() (string, error) { return "", fmt.Errorf("the file was replaced") }
	refusing.Ready = func(context.Context) bool { return true }
	refusing.Run(context.Background())
	if refusing.Live() || len(refused.lines("starts")) != 0 {
		t.Fatalf("a refused work core: live %v, starts %v", refusing.Live(), refused.lines("starts"))
	}
}

// TestWorkCoreNeedsThreeFailedAsksInARowToLeaveLive: one answer makes the core live and clears the failures; fewer than
// ReadyFailures failures in a row keep it live, the last one takes it off, and an answer brings it back. A core that never
// answered is not live.
func TestWorkCoreNeedsThreeFailedAsksInARowToLeaveLive(t *testing.T) {
	sup := &workCoreSupervisor{}
	sup.observe(false)
	sup.observe(false)
	sup.observe(false)
	if sup.Live() {
		t.Fatal("live without an answer")
	}
	sup.observe(true)
	if !sup.Live() {
		t.Fatal("not live after an answer")
	}
	sup.observe(false)
	sup.observe(false)
	if !sup.Live() {
		t.Fatal("two failures took the core off")
	}
	sup.observe(true) // clears the count
	sup.observe(false)
	sup.observe(false)
	if !sup.Live() {
		t.Fatal("the failures were not cleared by the answer")
	}
	sup.observe(false)
	if sup.Live() {
		t.Fatal("three failures in a row left the core live")
	}
	sup.observe(true)
	if !sup.Live() {
		t.Fatal("an answer did not bring the core back")
	}
}

// socketServer listens on a short path and handles every connection with handle until the test ends; it returns the data
// directory the supervisor would use.
func socketServer(t *testing.T, handle func(c net.Conn, release <-chan struct{})) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "wc")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	l, err := net.Listen("unix", filepath.Join(dir, workSocketName))
	if err != nil {
		t.Skipf("no unix sockets here: %v", err)
	}
	release := make(chan struct{})
	var wg sync.WaitGroup
	wg.Go(func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			wg.Go(func() { defer func() { _ = c.Close() }(); handle(c, release) })
		}
	})
	t.Cleanup(func() { close(release); _ = l.Close(); wg.Wait() })
	return dir
}

// TestWorkCoreAnswersOnlyWithAProtocolAnswer: without a test hook the core answers when the ping gets a well-formed answer of
// the protocol. A socket that accepts the connection and never answers, one that answers garbage, a refusal, a missing
// socket and the stale file of a dead core are no answer, and the silent one is given up within the timeout.
func TestWorkCoreAnswersOnlyWithAProtocolAnswer(t *testing.T) {
	ctx := context.Background()
	serving := socketServer(t, func(c net.Conn, _ <-chan struct{}) {
		_, _ = io.Copy(io.Discard, c) // the request ends with the close of its write side
		_, _ = c.Write([]byte(`{"v":1}` + "\n"))
	})
	if !(&workCoreSupervisor{DataDir: serving}).answers(ctx) {
		t.Fatal("a serving core did not answer")
	}
	silent := socketServer(t, func(_ net.Conn, release <-chan struct{}) { <-release })
	start := time.Now()
	if (&workCoreSupervisor{DataDir: silent, ReadyTimeout: 100 * time.Millisecond}).answers(ctx) {
		t.Fatal("a socket that accepts and stays silent answered")
	}
	if took := time.Since(start); took > 3*time.Second {
		t.Fatalf("the silent socket was waited for %s", took)
	}
	for name, reply := range map[string]string{"garbage": "not json\n", "refusal": `{"v":1,"error":{"code":"internal","message":"internal error"}}` + "\n", "another protocol": `{"v":9}` + "\n"} {
		dir := socketServer(t, func(c net.Conn, _ <-chan struct{}) {
			_, _ = io.Copy(io.Discard, c)
			_, _ = c.Write([]byte(reply))
		})
		if (&workCoreSupervisor{DataDir: dir}).answers(ctx) {
			t.Errorf("%s answered", name)
		}
	}
	empty, err := os.MkdirTemp("", "wc")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(empty) })
	sup := &workCoreSupervisor{DataDir: empty}
	if sup.answers(ctx) {
		t.Fatal("answers without a socket")
	}
	if err := os.WriteFile(filepath.Join(empty, workSocketName), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if sup.answers(ctx) {
		t.Fatal("answers on the stale file of a dead core")
	}
}

// TestWorkCoreThatAcceptsButNeverAnswersIsTakenOff: with the real ping, a core whose socket accepts connections and then
// does not answer stops counting as live after ReadyFailures asks, which takes the announcement of work_core_v1 with it, and
// an answer brings it back.
func TestWorkCoreThatAcceptsButNeverAnswersIsTakenOff(t *testing.T) {
	var serving atomic.Bool
	serving.Store(true)
	dir := socketServer(t, func(c net.Conn, release <-chan struct{}) {
		if serving.Load() {
			_, _ = io.Copy(io.Discard, c)
			_, _ = c.Write([]byte(`{"v":1}` + "\n"))
			return
		}
		<-release
	})
	sup := &workCoreSupervisor{DataDir: dir, ReadyEvery: 5 * time.Millisecond, ReadyTimeout: 100 * time.Millisecond}
	done := make(chan struct{})
	finished := make(chan struct{})
	go func() { defer close(finished); sup.watchReady(done) }()
	waitFor(t, "live", sup.Live)
	serving.Store(false)
	waitFor(t, "live to end", func() bool { return !sup.Live() })
	serving.Store(true)
	waitFor(t, "live again", sup.Live)
	close(done)
	<-finished
	if sup.Live() {
		t.Fatal("live after the watching ended")
	}
}

// TestStoppingTheWatchDoesNotWaitForAPingInFlight: a ping that waits for a silent core ends when the watching ends, not
// after its timeout.
func TestStoppingTheWatchDoesNotWaitForAPingInFlight(t *testing.T) {
	var accepted atomic.Int32
	dir := socketServer(t, func(_ net.Conn, release <-chan struct{}) { accepted.Add(1); <-release })
	sup := &workCoreSupervisor{DataDir: dir, ReadyEvery: time.Hour, ReadyTimeout: time.Minute}
	done := make(chan struct{})
	finished := make(chan struct{})
	go func() { defer close(finished); sup.watchReady(done) }()
	waitFor(t, "the ping to be in flight", func() bool { return accepted.Load() == 1 })
	start := time.Now()
	close(done)
	select {
	case <-finished:
	case <-time.After(5 * time.Second):
		t.Fatal("stopping waited for the ping in flight")
	}
	if took := time.Since(start); took > 2*time.Second {
		t.Fatalf("stopping took %s", took)
	}
}

func TestDeviceWorkCoreGetsNoSecretsEvenFromInheritedEnvironment(t *testing.T) {
	t.Setenv("HOST_PROVIDER_VAULT_KEY", "synthetic")
	cfg := config.HostWorkerConfig{VaultKeyID: config.DeviceVaultID, VaultKey: "synthetic", VaultPreviousKeys: "synthetic"}
	env := workCoreEnv(cfg, t.TempDir())
	if !slices.Contains(env, "HOST_PROVIDER_VAULT_KEY_ID=device-v2") {
		t.Fatal("missing device vault reference")
	}
	for _, entry := range env {
		if strings.HasPrefix(entry, "HOST_PROVIDER_VAULT_KEY=") || strings.HasPrefix(entry, "HOST_PROVIDER_VAULT_PREVIOUS_KEYS=") {
			t.Fatal("vault material exported to WorkCore")
		}
	}
}
