package hostworker

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	orch "github.com/shanja-glinka/agent-threads/services/main/internal/domain/orchestration"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/loopv1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/orchv1"
)

// jobServer is the server a job talks to: its answers to a heartbeat and to an upload are set by the test.
type jobServer struct {
	ports.HostLink
	WorkFileClient
	mu       sync.Mutex
	beat     func(n int) (bool, error)
	upload   func(n int) error
	receipts error
	beats    int
	uploads  int
	got      map[string][]byte
	taken    []orch.Receipt
}

func (s *jobServer) Heartbeat(context.Context, string, int64) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.beats++
	if s.beat == nil {
		return false, nil
	}
	return s.beat(s.beats)
}

func (s *jobServer) Receipts(_ context.Context, _ string, r []orch.Receipt) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.receipts != nil {
		return s.receipts
	}
	s.taken = append(s.taken, r...)
	return nil
}

func (s *jobServer) SendHelperFile(_ context.Context, _ string, _ int64, _ int, name string, body io.Reader, _ int64, _ string) error {
	data, err := io.ReadAll(body)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.uploads++
	if s.upload != nil {
		if err := s.upload(s.uploads); err != nil {
			return err
		}
	}
	if s.got == nil {
		s.got = map[string][]byte{}
	}
	s.got[name] = data
	return nil
}

// ackJournal keeps receipts until they are acknowledged and lists the turns whose end is not proven.
type ackJournal struct {
	replayJournal
	owed []ports.ProvableTurn
}

func (j *ackJournal) MarkTurn(context.Context, string, int64, string) error { return nil }
func (j *ackJournal) TurnGone(context.Context, string, int64) error         { return nil }
func (j *ackJournal) ProvableTurns(context.Context) ([]ports.ProvableTurn, error) {
	return slices.Clone(j.owed), nil
}

type jobExec struct{ ports.CLIExecutor }

func (jobExec) RunWorkspace(context.Context, ports.Turn, orch.WorkspaceProfile, chan<- ports.TurnEvent) (ports.TurnResult, error) {
	return ports.TurnResult{}, nil
}

func (jobExec) ProbeWorkspace(context.Context, string, string, []string) (orch.CanaryReport, error) {
	return orch.CanaryReport{}, nil
}

func jobWorker(server *jobServer, state string) *Worker {
	once := WorkFileRetry{Attempts: 1}
	return &Worker{
		link: server, log: slog.New(slog.DiscardHandler),
		cfg: Config{
			HostID: "mac", StateRoot: state, Personal: true, Work: &WorkHost{}, Now: time.Now, Journal: &ackJournal{},
			WorkFiles: &WorkFileTransfer{client: server, retry: once},
		},
	}
}

func jobEnvelope(attempt, container string, leg int) ports.Envelope {
	return ports.Envelope{
		AttemptID: attempt, Fence: 3, LeaseTTL: 600 * time.Millisecond, Executor: "codex", Tools: "none",
		Authority: &orch.ProviderAuthority{PersonalHostID: "mac", BudgetOwnerID: "owner", ContainerID: container},
		Payload: ports.Payload{LoopParent: &orchv1.LoopParent{
			Workspace: true, FileMaxBytes: loopv1.HelperStreamFileMaxBytes, Job: &orchv1.LoopJob{Key: "task-1", Leg: leg, Shown: leg - 1},
		}},
	}
}

// leg is one leg of a job as handle runs it: work is what the CLI does in the folder.
func leg(t *testing.T, w *Worker, attemptID string, n int, work func(folder string)) *attempt {
	t.Helper()
	env := jobEnvelope(attemptID, "chat", n)
	job, code := w.beginJob(t.Context(), env)
	if code != "" {
		t.Fatalf("leg %d refused: %s", n, code)
	}
	a := &attempt{w: w, env: env, job: job}
	ws, note := w.helperWorkspace(env, ports.Turn{Home: filepath.Join(w.sessionRoot(env), "home")}, jobExec{}, job)
	if ws == nil {
		t.Fatalf("no folder: %s", note)
	}
	stop := job.clock()
	work(ws.Folder)
	stop()
	result, _ := w.withHelperFiles(t.Context(), attemptID, ws.Folder, ports.TurnResult{Output: json.RawMessage(`{"reply":"done"}`)}, func(int, string, *os.File, int64, string) error { return nil })
	w.finishJob(t.Context(), a, resultReceipt{TurnResult: result})
	removeHelperWorkspace(ws, job)
	job.finish(true)
	return a
}

func put(t *testing.T, folder, name string, data []byte) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(folder, name), data, 0o600); err != nil {
		t.Fatal(err)
	}
}

func (s *jobServer) results(t *testing.T) (files [][]helperFile, ran []*int64) {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, r := range s.taken {
		var body struct {
			Files []helperFile `json:"files"`
			loopv1.ComputerJobRunReport
		}
		if r.Kind != orch.ReceiptResult {
			continue
		}
		if err := json.Unmarshal(r.Body, &body); err != nil {
			t.Fatal(err)
		}
		files, ran = append(files, body.Files), append(ran, body.RanMS)
	}
	return files, ran
}

func names(files []helperFile) (out []string) {
	for _, f := range files {
		out = append(out, f.Name)
	}
	return out
}

// D-238: the second leg goes on in the folder of the first, no other chat finds it, and no leg enters while another one may still work there.
func TestASecondLegGoesOnInTheFolderOfTheFirst(t *testing.T) {
	w := jobWorker(&jobServer{}, t.TempDir())
	var first string
	leg(t, w, "a-1", 1, func(folder string) {
		first = folder
		put(t, folder, "NOTES.md", []byte("step 1 done"))
		if _, code := w.beginJob(t.Context(), jobEnvelope("a-2", "chat", 2)); code != "task_session_busy" {
			t.Fatalf("a second leg beside the first: %q", code)
		}
	})
	if w.jobRoot(jobEnvelope("a-2", "chat", 2)) == w.jobRoot(jobEnvelope("a-2", "another chat", 2)) {
		t.Fatal("another chat shares the folder of the job")
	}
	leg(t, w, "a-2", 2, func(folder string) {
		if notes, err := os.ReadFile(filepath.Join(folder, "NOTES.md")); err != nil || folder != first || string(notes) != "step 1 done" {
			t.Fatalf("the second leg found %q %v in %s", notes, err, folder)
		}
	})
	// A leg the program lost keeps the folder until its end is proven.
	lost, code := w.beginJob(t.Context(), jobEnvelope("a-3", "chat", 3))
	if code != "" {
		t.Fatal(code)
	}
	lost.finish(false)
	w.cfg.Journal.(*ackJournal).owed = []ports.ProvableTurn{{AttemptID: "a-3"}}
	if _, code := w.beginJob(t.Context(), jobEnvelope("a-4", "chat", 4)); code != "task_session_unproven" {
		t.Fatalf("a leg beside one whose end is not proven: %q", code)
	}
	w.cfg.Journal.(*ackJournal).owed = nil
	if next, code := w.beginJob(t.Context(), jobEnvelope("a-4", "chat", 4)); code != "" {
		t.Fatalf("a leg after the proof: %q", code)
	} else {
		next.finish(true)
	}
}

// D-238: a finished file comes to the chat once; a changed one comes again, and the folder keeps all of them.
func TestAFileOfAJobComesOnce(t *testing.T) {
	server := &jobServer{}
	w := jobWorker(server, t.TempDir())
	big := bytes.Repeat([]byte("a"), loopv1.HelperFileMaxBytes+1)
	leg(t, w, "a-1", 1, func(folder string) {
		put(t, folder, "out/table.csv", []byte("1"))
		put(t, folder, "out/big.bin", big)
	})
	leg(t, w, "a-2", 2, func(folder string) {
		put(t, folder, "out/table.csv", []byte("2"))
		if got, err := os.ReadFile(filepath.Join(folder, "out", "big.bin")); err != nil || !bytes.Equal(got, big) {
			t.Fatalf("a sent file left the folder of the job: %v", err)
		}
	})
	leg(t, w, "a-3", 3, func(string) {})
	files, ran := server.results(t)
	if len(files) != 3 || !slices.Equal(names(files[0]), []string{"big.bin", "table.csv"}) || !slices.Equal(names(files[1]), []string{"table.csv"}) || len(files[2]) != 0 {
		t.Fatalf("files of the results: %+v", files)
	}
	if server.uploads != 1 || !bytes.Equal(server.got["big.bin"], big) || ran[0] == nil {
		t.Fatalf("uploads %d, time %v", server.uploads, ran)
	}
	if last := string(server.taken[len(server.taken)-1].Body); !strings.Contains(last, "Not sent again") {
		t.Fatalf("the owner is not told why no file came: %s", last)
	}
}

// The owner stopped the job while its result was on the way: the chat hid it, so its files come again with the next leg and the earlier ones do not.
func TestAFileNobodySawComesAgain(t *testing.T) {
	server := &jobServer{}
	w := jobWorker(server, t.TempDir())
	leg(t, w, "a-1", 1, func(folder string) { put(t, folder, "out/one.csv", []byte("1")) })
	leg(t, w, "a-2", 2, func(folder string) { put(t, folder, "out/two.csv", []byte("2")) })
	env := jobEnvelope("a-3", "chat", 3)
	env.Payload.LoopParent.Job.Shown = 1
	job, code := w.beginJob(t.Context(), env)
	if code != "" {
		t.Fatal(code)
	}
	job.finish(true) // the server gave the leg back before the CLI started: the next one is asked the same
	env = jobEnvelope("a-4", "chat", 4)
	env.Payload.LoopParent.Job.Shown = 1
	if job, code = w.beginJob(t.Context(), env); code != "" {
		t.Fatal(code)
	}
	state, _ := w.readJob(job.root)
	job.finish(true)
	if one, two := digestHex([]byte("1")), digestHex([]byte("2")); !slices.Contains(state.Sent, one) || slices.Contains(state.Sent, two) {
		t.Fatalf("what counts as sent: %v", state.Sent)
	}
}

// F11: a file that cannot leave waits for the connection, across a restart of the program too, and goes with the same report; it counts as
// sent only once the server took that report.
func TestFilesOfAFinishedLegWaitForTheConnection(t *testing.T) {
	big := bytes.Repeat([]byte("b"), loopv1.HelperFileMaxBytes+1)
	server := &jobServer{
		upload:   func(int) error { return wire.NewError(wire.CodeUnavailable, "") },
		receipts: errors.New("offline"),
	}
	w := jobWorker(server, t.TempDir())
	a := leg(t, w, "a-1", 1, func(folder string) { put(t, folder, "out/big.bin", big) })
	root := a.job.root
	if d, ok := w.readDelivery(root); !ok || d.Sealed || len(w.cfg.Journal.(*ackJournal).receipts) != 0 {
		t.Fatalf("the result went out without its file: %+v %v", d, ok)
	}
	if _, code := w.beginJob(t.Context(), jobEnvelope("a-2", "chat", 2)); code != "task_session_busy" {
		t.Fatalf("a leg began before the result of the last one was out: %q", code)
	}

	restarted := jobWorker(server, w.cfg.StateRoot)
	restarted.loadDeliveries()
	server.beat = func(n int) (bool, error) { return false, map[bool]error{true: orch.ErrLeaseLost}[n%2 == 0] }
	server.upload = func(n int) error {
		if n < 4 {
			return wire.NewError(wire.CodeNotFound, "") // the lease of the leg is not back yet
		}
		return nil
	}
	for range 12 {
		restarted.deliverJob(t.Context(), root)
	}
	if !bytes.Equal(server.got["big.bin"], big) {
		t.Fatal("the file did not come after the connection was back")
	}
	if s, _ := restarted.readJob(root); s.Done || len(s.Sent) != 0 {
		t.Fatalf("a file counts as sent before the server took the report: %+v", s)
	}
	server.receipts = nil
	if err := restarted.Replay(t.Context()); err != nil {
		t.Fatal(err)
	}
	files, _ := server.results(t)
	if len(files) != 1 || len(files[0]) != 1 || files[0][0].Stream != 1 || files[0][0].Attempt != "a-1" {
		t.Fatalf("results after the restart: %+v", files)
	}
	if s, _ := restarted.readJob(root); !s.Done || !slices.Equal(s.Sent, []string{digestHex(big)}) {
		t.Fatalf("the sent file is not remembered: %+v", s)
	}
	if _, waits := restarted.readDelivery(root); waits {
		t.Fatal("the delivery did not end")
	}
}

// F11: the owner's stop reaches a leg that only delivers, and its files do not count as sent; a report never waits forever for a file.
func TestADeliveryEndsByTheStopOrWithoutTheFile(t *testing.T) {
	big := bytes.Repeat([]byte("c"), loopv1.HelperFileMaxBytes+1)
	server := &jobServer{beat: func(int) (bool, error) { return true, nil }}
	w := jobWorker(server, t.TempDir())
	a := leg(t, w, "a-1", 1, func(folder string) { put(t, folder, "out/big.bin", big) })
	if _, waits := w.readDelivery(a.job.root); waits || len(server.taken) != 1 || server.taken[0].Kind != orch.ReceiptCancelled || server.uploads != 0 {
		t.Fatalf("a stopped delivery: %+v", server.taken)
	}
	if s, _ := w.readJob(a.job.root); s.Done || len(s.Sent) != 0 {
		t.Fatalf("a stopped leg marked its files as sent: %+v", s)
	}

	server = &jobServer{beat: func(int) (bool, error) { return false, orch.ErrLeaseLost }}
	w = jobWorker(server, t.TempDir())
	a = leg(t, w, "a-1", 1, func(folder string) { put(t, folder, "out/big.bin", big) })
	for range jobRefusedMax {
		w.deliverJob(t.Context(), a.job.root)
	}
	files, _ := server.results(t)
	if len(files) != 1 || files[0][0].Stream != 0 || files[0][0].KeptAt == "" {
		t.Fatalf("the report without its file: %+v", files)
	}
	if got, err := os.ReadFile(files[0][0].KeptAt); err != nil || !bytes.Equal(got, big) {
		t.Fatalf("the named place holds no file: %v", err)
	}
	if s, _ := w.readJob(a.job.root); len(s.Sent) != 0 {
		t.Fatal("a file that stayed here counts as sent")
	}
}

// D-238: a leg asks on after it lost its lease, so the owner's stop still reaches it; any other turn only finishes.
func TestTheHeartbeatOfALegOutlivesItsLease(t *testing.T) {
	answers := func(n int) (bool, error) {
		if n < 3 {
			return false, orch.ErrLeaseLost
		}
		return true, nil
	}
	for name, want := range map[string]error{"a leg": errCancelRequested, "another turn": nil} {
		t.Run(name, func(t *testing.T) {
			server := &jobServer{beat: answers}
			w := jobWorker(server, t.TempDir())
			env := jobEnvelope("a-1", "chat", 1)
			if want == nil {
				env.Payload.LoopParent.Job = nil
			}
			ctx, cancel := context.WithCancelCause(t.Context())
			defer cancel(nil)
			w.heartbeat(ctx, env, cancel, make(chan struct{}))
			if got := context.Cause(ctx); !errors.Is(got, want) {
				t.Fatalf("cause %v after %d heartbeats", got, server.beats)
			}
		})
	}
}

// Contract 9 of D-238: an unused job goes after its term and a finished one also for space, never one in use, unfinished or not delivered.
func TestTheSweepSparesWhatAJobMayStillNeed(t *testing.T) {
	w := jobWorker(&jobServer{}, t.TempDir())
	now := time.Now()
	w.cfg.Now = func() time.Time { return now }
	make1 := func(name string, age time.Duration, done bool, size int64) string {
		root := filepath.Join(w.cfg.StateRoot, "sessions", jobRootPrefix+name)
		if err := os.MkdirAll(filepath.Join(root, helperFilesDir, "native-looking"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := w.changeJob(root, func(s *jobState) { s.Key, s.Done = name, done }); err != nil {
			t.Fatal(err)
		}
		put(t, root, "files/data", nil)
		if err := os.Truncate(filepath.Join(root, "files", "data"), size); err != nil {
			t.Fatal(err)
		}
		at := now.Add(-age)
		if err := os.Chtimes(filepath.Join(root, jobStateName), at, at); err != nil {
			t.Fatal(err)
		}
		return root
	}
	const day = 24 * time.Hour
	old, running, waiting := make1("old", 15*day, false, 1), make1("running", 15*day, false, 1), make1("waiting", 15*day, false, 1)
	unfinished, big, small, fresh := make1("unfinished", 6*day, false, 6<<30), make1("big", 5*day, true, 3<<30), make1("small", 3*day, true, 1<<30), make1("fresh", time.Hour, true, 3<<30)
	lock, err := holdTask(running)
	if err != nil {
		t.Fatal(err)
	}
	defer (&taskTurn{lock: lock}).release()
	if err := writeRootJSON(waiting, jobDeliveryName, jobDelivery{Attempt: "a", Fence: 1}); err != nil {
		t.Fatal(err)
	}
	w.sweepAllRestored(t.Context())
	w.sweepJobs(t.Context())
	for root, stays := range map[string]bool{old: false, running: true, waiting: true, unfinished: true, big: false, small: true, fresh: true} {
		if _, err := os.Stat(filepath.Join(root, helperFilesDir, "native-looking")); (err == nil) != stays {
			t.Errorf("%s stays=%v: %v", filepath.Base(root), stays, err)
		}
	}
}

// F16: a live turn of a conversation holds the computer awake exactly as long as it has its slot.
func TestALiveTurnHoldsTheComputerAwake(t *testing.T) {
	held := 0
	l := (&AssistantLoops{cfg: AssistantLoopsConfig{MaxActive: 1}}).WithKeepAwake(func() func() { held++; return func() { held-- } })
	s, waiting := &loopSession{}, &loopSession{}
	first := l.takeSlot(s)
	if again := l.takeSlot(s); !first || !again || l.takeSlot(waiting) || held != 1 {
		t.Fatalf("holds of one running turn: %d", held)
	}
	s.st.ActiveTurn = "turn"
	l.dropSlot(s)
	if held != 1 {
		t.Fatal("the computer may sleep under a running turn")
	}
	s.st.ActiveTurn = ""
	l.dropSlot(s)
	l.dropSlot(s)
	if held != 0 {
		t.Fatalf("holds after the turn: %d", held)
	}
}

func TestComputerVariableReplayClosesJobWithoutUploadingFiles(t *testing.T) {
	server := &jobServer{upload: func(int) error { return wire.NewError(wire.CodeUnavailable, "") }}
	w := jobWorker(server, t.TempDir())
	a := leg(t, w, "leg-1", 1, func(folder string) {
		put(t, folder, "out/private-archive.bin", bytes.Repeat([]byte("a"), loopv1.HelperFileMaxBytes+1))
	})
	root := a.job.root
	if _, ok := w.readDelivery(root); !ok {
		t.Fatal("missing pending delivery")
	}
	restarted := jobWorker(server, w.cfg.StateRoot)
	restarted.Protected = ProtectedPatterns{"private-archive", "executor_error", "readForeign"}
	restarted.loadDeliveries()
	server.upload = nil
	restarted.deliverJob(t.Context(), root)
	if _, ok := restarted.readDelivery(root); ok || len(server.got) != 0 || len(server.taken) != 1 || server.taken[0].Kind != orch.ReceiptError || bytes.Contains(server.taken[0].Body, []byte("private-archive")) {
		t.Fatal("protected replay blocked the next leg or sent private content")
	}
}
