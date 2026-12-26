package worksqlite_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	orch "github.com/shanja-glinka/agent-threads/services/main/internal/domain/orchestration"
	coreports "github.com/shanja-glinka/agent-threads/services/main/internal/ports"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workfilesv1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workskillv1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workv1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/hostfiles"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/worksqlite"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/hostworker"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/workruntime"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// The inbound path of the files of a message, in one process (IMPL-071 P7, stage 4): the real journal of the work core (SQLite), the
// real file store of the computer (adapters/hostfiles), the real commands and native reads of the work core, and a fake of what is on
// the other side of the network, Core, which serves the bytes and takes the confirmations.

const e2eWork = "work-e2e"

var e2eFixed = time.Date(2026, 11, 15, 9, 0, 0, 0, time.UTC)

type e2eClock struct{}

func (e2eClock) Now() time.Time { return e2eFixed }

// e2eClient is Core as the host sees it: the bytes of each announced file, and the confirmations it took.
type e2eClient struct {
	bytes map[string][]byte
	fail  map[string]error
	// failOnce fails the first download of a file and lets the next one through: a temporary failure.
	failOnce map[string]error
	confirms map[string]string // file id -> "delivered" or "failed:<reason>"
	downs    int
}

func newE2EClient() *e2eClient {
	return &e2eClient{bytes: map[string][]byte{}, fail: map[string]error{}, failOnce: map[string]error{}, confirms: map[string]string{}}
}

func (c *e2eClient) Download(_ context.Context, id string, w io.Writer, _ int64) (string, error) {
	c.downs++
	if err := c.fail[id]; err != nil {
		return "", err
	}
	if err := c.failOnce[id]; err != nil {
		delete(c.failOnce, id)
		return "", err
	}
	b, ok := c.bytes[id]
	if !ok {
		return "", errors.New("unknown file")
	}
	if _, err := w.Write(b); err != nil {
		return "", err
	}
	return "", nil
}

func (c *e2eClient) Upload(context.Context, string, io.Reader, int64, string) (workfilesv1.PutResponse, error) {
	return workfilesv1.PutResponse{}, errors.New("not used")
}

func (c *e2eClient) Confirm(_ context.Context, id string, delivered bool, reason string) (workfilesv1.ConfirmResponse, error) {
	if delivered {
		c.confirms[id] = "delivered"
	} else {
		c.confirms[id] = "failed:" + reason
	}
	return workfilesv1.ConfirmResponse{V: 1, FileID: id}, nil
}

// e2eStore adapts the real store of the computer the way cmd/hostworker does, with a budget for the copies of a turn that the test sets.
type e2eStore struct {
	store  *hostfiles.Store
	budget int64
}

func (s e2eStore) Put(ctx context.Context, id string, r io.Reader, limit int64) (hostworker.WorkFilePut, error) {
	res, err := s.store.Put(ctx, id, r, limit)
	return hostworker.WorkFilePut{Size: res.Size, SHA256: res.SHA256}, err
}
func (s e2eStore) Open(id string) (*os.File, error) { return s.store.Open(id) }
func (s e2eStore) Size(id string) (size int64, ok bool, err error) {
	info, err := s.store.Stat(id)
	if errors.Is(err, hostfiles.ErrNotFound) {
		return 0, false, nil
	}
	return info.Size, err == nil, err
}

func (s e2eStore) OpenSession(dir string) (hostworker.WorkFileSession, error) {
	root, err := hostfiles.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	return &e2eSession{store: s.store, root: root, budget: hostfiles.NewTurnBudget(s.budget)}, nil
}

type e2eSession struct {
	store  *hostfiles.Store
	root   *hostfiles.Root
	budget *hostfiles.TurnBudget
}

func (s *e2eSession) Copy(ctx context.Context, id, name string) (string, error) {
	c, err := s.store.Materialize(ctx, s.root, s.budget, id, name, false)
	return c.RelPath, err
}

func (s *e2eSession) CopyForRequest(ctx context.Context, id, name string) (string, error) {
	c, err := s.store.Materialize(ctx, s.root, s.budget, id, name, true)
	return c.RelPath, err
}
func (s *e2eSession) Release() error { return s.store.Release(s.root, s.budget) }
func (s *e2eSession) Close() error   { return s.root.Close() }

// e2eCore is the work core as the inbox sees it: the journal and the commands.
type e2eCore struct {
	store *worksqlite.Store
	cmd   *workruntime.Command
}

func (c e2eCore) PendingFiles(ctx context.Context) ([]workv1.PendingFile, error) {
	st, err := c.store.Load(ctx, e2eWork)
	if err != nil {
		return nil, err
	}
	var out []workv1.PendingFile
	for _, f := range st.PendingFiles() {
		out = append(out, workv1.PendingFile{WorkID: e2eWork, FileID: f.ID, MessageID: f.MessageID, Bytes: f.Bytes, SHA256: f.SHA256})
	}
	return out, nil
}

func (c e2eCore) SettleFile(ctx context.Context, workID, commandID, fileID string, delivered bool, reason string) error {
	_, err := c.cmd.Execute(ctx, workruntime.CommandRequest{
		WorkID: workID, CommandID: commandID, Actor: "host:files", Origin: threadcore.OriginSystem,
		Op: work.SettleFileInput{FileID: fileID, Delivered: delivered, Reason: reason},
	})
	return err
}

// e2eCaller is the participant callback of the host: the native skills of the work core.
type e2eCaller struct{ skills *workruntime.Skills }

func e2eBinding(b ports.WorkParticipantBinding) workskillv1.Binding {
	return workskillv1.Binding{Ref: b.Ref, HostAttemptID: b.HostAttemptID, HostFence: b.HostFence, HostGeneration: b.HostGeneration}
}

func (c e2eCaller) OpenParticipant(ctx context.Context, b ports.WorkParticipantBinding, catalog string, names []string) ([]ports.WorkParticipantReceiptNotice, error) {
	_, err := c.skills.Open(ctx, e2eBinding(b), catalog, names)
	return nil, err
}

func (c e2eCaller) ParticipantCall(ctx context.Context, b ports.WorkParticipantBinding, call ports.WorkParticipantCall) (ports.WorkParticipantResponse, error) {
	out, err := c.skills.Call(ctx, e2eBinding(b), workskillv1.Call{RequestID: call.RequestID, Operation: call.Operation, Args: call.Args})
	return ports.WorkParticipantResponse{
		RequestID: out.RequestID, ReceiptID: out.ReceiptID, Status: string(out.Status), Effect: string(out.Effect), Code: out.Code, Message: out.Message,
		Field: out.Field, TargetID: out.TargetID, Recovery: out.Recovery, Data: out.Data,
	}, err
}

func (c e2eCaller) CloseParticipant(ctx context.Context, b ports.WorkParticipantBinding) error {
	return c.skills.Close(ctx, e2eBinding(b))
}

func (c e2eCaller) CloseParticipantUnstarted(ctx context.Context, b ports.WorkParticipantBinding) error {
	return c.skills.CloseUnstarted(ctx, e2eBinding(b))
}

// e2eRig is one computer with its work core.
type e2eRig struct {
	t        *testing.T
	dir      string // the work data directory
	files    string // the file store directory
	store    *worksqlite.Store
	cmd      *workruntime.Command
	skills   *workruntime.Skills
	hostFile *hostfiles.Store
	client   *e2eClient
	budget   int64
	n        int
}

func newE2ERig(t *testing.T, budget int64) *e2eRig {
	t.Helper()
	r := &e2eRig{t: t, dir: filepath.Join(t.TempDir(), "data"), files: filepath.Join(t.TempDir(), "files"), client: newE2EClient(), budget: budget}
	r.open()
	w := work.Work{
		ID: e2eWork, OwnerID: "owner", ConfigRevision: "cfg", RepresentativeID: "lead", Coop: true,
		Participants: []work.Participant{{ID: "lead", AgentID: "agent-lead", Roles: []string{"member"}, DefaultRole: "member"}, {ID: "bob", AgentID: "agent-bob", Roles: []string{"member"}, DefaultRole: "member"}},
		Roles:        []work.RoleSpec{{Key: "member"}}, Limits: work.Limits{MaxParallelPerParticipant: 2, MaxAttempts: 5, ContinuesPerItem: 5},
	}
	r.apply(func(s work.State) (work.State, []work.Event, []work.Outgoing, error) {
		return s.RegisterWork(work.RegisterWorkInput{CommandRef: "register", Origin: threadcore.OriginSystem, Work: w})
	})
	if err := r.store.SetCoop(context.Background(), e2eWork); err != nil {
		t.Fatal(err)
	}
	return r
}

// open opens the journal and the store of files, as the start of the program does.
func (r *e2eRig) open() {
	r.t.Helper()
	var err error
	if r.store, err = worksqlite.Open(context.Background(), r.dir, e2eClock{}); err != nil {
		r.t.Fatal(err)
	}
	if r.hostFile, err = hostfiles.OpenStore(hostfiles.Config{Dir: r.files}); err != nil {
		r.t.Fatal(err)
	}
	r.cmd = workruntime.NewCommand(r.store)
	r.skills = workruntime.NewSkills(r.store).WithClock(e2eClock{})
}

// restart is the stop of the program and its start: nothing is kept but the journal and the store.
func (r *e2eRig) restart() {
	r.t.Helper()
	if err := r.store.Close(); err != nil {
		r.t.Fatal(err)
	}
	if err := r.hostFile.Close(); err != nil {
		r.t.Fatal(err)
	}
	r.open()
}

func (r *e2eRig) close() {
	_ = r.store.Close()
	_ = r.hostFile.Close()
}

func (r *e2eRig) apply(fn func(work.State) (work.State, []work.Event, []work.Outgoing, error)) work.State {
	r.t.Helper()
	r.n++
	_, s, err := r.store.Apply(context.Background(), e2eWork, "fixture-"+string(rune('a'+r.n)), "fp-"+string(rune('a'+r.n)), fn)
	if err != nil {
		r.t.Fatal(err)
	}
	return s
}

func (r *e2eRig) load() work.State {
	r.t.Helper()
	s, err := r.store.Load(context.Background(), e2eWork)
	if err != nil {
		r.t.Fatal(err)
	}
	return s
}

// transfer builds the transfer between the store of the computer and the fake Core.
func (r *e2eRig) transfer() *hostworker.WorkFileTransfer {
	r.t.Helper()
	tr, err := hostworker.NewWorkFileTransfer(e2eStore{store: r.hostFile, budget: r.budget}, r.client, hostworker.WorkFileRetry{Attempts: 1})
	if err != nil {
		r.t.Fatal(err)
	}
	return tr
}

func (r *e2eRig) inbox() *hostworker.WorkFileInbox {
	r.t.Helper()
	in, err := hostworker.NewWorkFileInbox(e2eCore{store: r.store, cmd: r.cmd}, r.transfer(), slog.New(slog.NewTextHandler(testWriter{r.t}, nil)))
	if err != nil {
		r.t.Fatal(err)
	}
	return in
}

// facts registers the bytes of a file at the fake Core and returns its facts as the message announces them.
func (r *e2eRig) facts(id, name, typ string, body []byte) work.MessageFileFacts {
	sum := sha256.Sum256(body)
	r.client.bytes[id] = body
	return work.MessageFileFacts{ID: id, Name: name, ContentType: typ, Bytes: int64(len(body)), SHA256: hex.EncodeToString(sum[:])}
}

// accept runs the command accept_message of the site with the files, as the bridge delivers it.
func (r *e2eRig) accept(commandID, item, text string, files ...work.MessageFileFacts) workruntime.CommandResult {
	r.t.Helper()
	res, err := r.cmd.Execute(context.Background(), workruntime.CommandRequest{
		WorkID: e2eWork, CommandID: commandID, Actor: "owner", Origin: threadcore.OriginHuman,
		Op: work.AcceptMessageInput{ItemID: item, MessageID: "msg-" + commandID, AddressedTo: "bob", Text: text, Files: files},
	})
	if err != nil {
		r.t.Fatalf("accept %s: %v", commandID, err)
	}
	return res
}

// start starts the attempt of bob and returns its execution request.
func (r *e2eRig) start(attempt string) string {
	r.t.Helper()
	r.apply(func(s work.State) (work.State, []work.Event, []work.Outgoing, error) {
		return s.Schedule(work.ScheduleInput{
			CommandRef: "schedule-" + attempt, Origin: threadcore.OriginSystem, ParticipantID: "bob", NowMs: 1000,
			Attempts: []work.AttemptSlot{{AttemptID: attempt, ExecutionRequestID: "ex-" + attempt}},
		})
	})
	return "ex-" + attempt
}

// turnFiles is the service of the files of a turn of this computer, and the envelope of the attempt with the request it runs for; the
// participant is opened as the host opens it at the start of a turn.
func (r *e2eRig) turnFiles(request string) (*hostworker.WorkTurnFiles, ports.Envelope) {
	r.t.Helper()
	caller := e2eCaller{skills: r.skills}
	env := ports.Envelope{AttemptID: "host-" + request, Fence: 1, HostGeneration: 1}
	env.Payload.WorkAttempt = &workskillv1.AttemptRef{WorkID: e2eWork, ExecutionRequestID: request}
	env.Payload.WorkSkillNames = coreports.WorkParticipantSkillsV1()
	if _, err := caller.OpenParticipant(context.Background(), e2eAttemptBinding(env), coreports.WorkParticipantSkillsVersionV1, env.Payload.WorkSkillNames); err != nil {
		r.t.Fatal(err)
	}
	return hostworker.NewWorkTurnFiles(r.transfer(), caller, slog.New(slog.DiscardHandler)), env
}

func e2eAttemptBinding(env ports.Envelope) ports.WorkParticipantBinding {
	return ports.WorkParticipantBinding{Ref: *env.Payload.WorkAttempt, HostAttemptID: env.AttemptID, HostFence: "1", HostGeneration: env.HostGeneration}
}

type testWriter struct{ t *testing.T }

func (w testWriter) Write(p []byte) (int, error) {
	w.t.Log(strings.TrimSpace(string(p)))
	return len(p), nil
}

func text(n int, c byte) []byte { return []byte(strings.Repeat(string(c), n)) }

const (
	e2eFileA = "00000000-0000-4000-8000-0000000000a1"
	e2eFileB = "00000000-0000-4000-8000-0000000000b2"
	e2eFileC = "00000000-0000-4000-8000-0000000000c3"
	e2eFileD = "00000000-0000-4000-8000-0000000000d4"
)

// TestInboundFilesFromTheCommandToTheLayerOfTheTurn is the whole path in one process: a command accept_message with two files, one of
// them that arrives wrong; the journal moves from pending to delivered and failed with the text kept; the same command again changes
// nothing; the program stops between the accept and the download and the files are still received after the start; the layer of the
// turn lists the files of its texts with the path of the delivered one; the turn gets the copy in its session, with the bytes of the
// store, and the image of the incoming message is handed to the model.
func TestInboundFilesFromTheCommandToTheLayerOfTheTurn(t *testing.T) {
	r := newE2ERig(t, 50<<20)
	defer r.close()
	ctx := context.Background()
	good := r.facts(e2eFileA, "notes.txt", "text/plain", []byte("first line\nsecond line\n"))
	png := r.facts(e2eFileB, "picture.png", "image/png", []byte("\x89PNG-bytes"))
	bad := r.facts(e2eFileC, "broken.bin", "application/octet-stream", []byte("announced bytes"))
	r.client.bytes[e2eFileC] = []byte("other bytes!!!!") // the bytes Core serves are not the announced ones

	res := r.accept("t1", "item-t1", "please read these", good, png, bad)
	st := r.load()
	if len(st.PendingFiles()) != 3 || st.Messages[0].Text != "please read these" || len(st.Items) != 1 {
		t.Fatalf("after the accept: %+v", st.Files)
	}

	// The same command again is the receipt of the first: nothing is added.
	if again := r.accept("t1", "item-t1", "please read these", good, png, bad); !again.Receipt.Replayed || len(r.load().Files) != 3 {
		t.Fatalf("the repeat of the command: %+v, %d files", again.Receipt, len(r.load().Files))
	}
	_ = res

	// The program stops after the accept and before any download: the journal and the store are all that is left.
	r.restart()
	if got := r.load().PendingFiles(); len(got) != 3 || r.client.downs != 0 {
		t.Fatalf("after the restart: %d pending, %d downloads", len(got), r.client.downs)
	}
	settled, left, err := r.inbox().Pass(ctx)
	if err != nil || settled != 3 || left != 0 {
		t.Fatalf("pass: settled %d left %d err %v", settled, left, err)
	}
	st = r.load()
	if byID(st, e2eFileA).State != work.FileDelivered || byID(st, e2eFileB).State != work.FileDelivered {
		t.Fatalf("delivered: %+v", st.Files)
	}
	if f := byID(st, e2eFileC); f.State != work.FileFailed || f.Reason != hostworker.ReasonBytesMismatch {
		t.Fatalf("a file with wrong bytes: %+v", f)
	}
	if st.Messages[0].Text != "please read these" {
		t.Fatal("the text did not survive a failed file")
	}
	if r.client.confirms[e2eFileA] != "delivered" || r.client.confirms[e2eFileC] != "failed:bytes_mismatch" {
		t.Fatalf("Core was told %v", r.client.confirms)
	}
	downs := r.client.downs
	if settled, left, err := r.inbox().Pass(ctx); err != nil || settled != 0 || left != 0 || r.client.downs != downs {
		t.Fatalf("a second pass: settled %d left %d err %v, downloads %d -> %d", settled, left, err, downs, r.client.downs)
	}

	// The turn: its layer names the files of its texts, the delivered ones with their path.
	request := r.start("a1")
	layer := r.load().Attempts[0].Snapshot.Context
	for _, want := range []string{"## Files attached to the messages shown above", e2eFileA, "path attachments/" + e2eFileA + "-notes.txt", "state failed", "reason bytes_mismatch"} {
		if !strings.Contains(layer, want) {
			t.Errorf("the layer lacks %q:\n%s", want, layer)
		}
	}
	w, env := r.turnFiles(request)
	session := filepath.Join(t.TempDir(), "tools")
	if err := os.MkdirAll(session, 0o700); err != nil {
		t.Fatal(err)
	}
	ws := &orch.WorkspaceProfile{Mode: workbridgev1.WorkspaceRead, Folder: t.TempDir(), Session: session}
	staged := w.Stage(ctx, env, ws, filepath.Join(t.TempDir(), "images"), 1<<20)
	if staged.Note != "" {
		t.Fatalf("every delivered file fits: note %q", staged.Note)
	}
	copied, err := os.ReadFile(filepath.Join(session, "attachments", e2eFileA+"-notes.txt"))
	if err != nil || string(copied) != "first line\nsecond line\n" {
		t.Fatalf("the copy in the session: %q, %v", copied, err)
	}
	if _, err := os.Stat(filepath.Join(session, "attachments", e2eFileC+"-broken.bin")); err == nil {
		t.Fatal("a failed file was copied")
	}
	if len(staged.Prepared) != 1 || staged.Prepared[0].ImageMIME != "image/png" || !strings.Contains(staged.Prepared[0].Note, "picture.png") {
		t.Fatalf("the image of the incoming message: %+v", staged.Prepared)
	}
	if img, err := os.ReadFile(staged.Prepared[0].ImagePath); err != nil || string(img) != "\x89PNG-bytes" {
		t.Fatalf("the image for the model: %q, %v", img, err)
	}
	staged.Release()
	if _, err := os.Stat(filepath.Join(session, "attachments", e2eFileA+"-notes.txt")); err == nil {
		t.Fatal("the copies of the turn stay after its end")
	}
}

func byID(s work.State, id string) work.MessageFile {
	for _, f := range s.Files {
		if f.ID == id {
			return f
		}
	}
	return work.MessageFile{}
}

// TestInboundFileThatCannotBeFetchedYetStaysPendingAndIsSentAgain: an unreachable Core settles nothing, and the next pass receives the file.
func TestInboundFileThatCannotBeFetchedYetStaysPendingAndIsSentAgain(t *testing.T) {
	r := newE2ERig(t, 50<<20)
	defer r.close()
	f := r.facts(e2eFileA, "a.txt", "text/plain", []byte("abc"))
	r.client.fail[e2eFileA] = io.ErrUnexpectedEOF
	r.accept("t1", "item-t1", "", f) // a message of files alone
	if st := r.load(); st.Items[0].Goal == "" || st.Messages[0].Text != "" {
		t.Fatalf("a message of files alone: %+v / %+v", st.Messages[0], st.Items[0])
	}
	settled, left, err := r.inbox().Pass(context.Background())
	if err != nil || settled != 0 || left != 1 || len(r.load().PendingFiles()) != 1 || len(r.client.confirms) != 0 {
		t.Fatalf("an unreachable Core: settled %d left %d err %v", settled, left, err)
	}
	delete(r.client.fail, e2eFileA)
	if settled, left, err = r.inbox().Pass(context.Background()); err != nil || settled != 1 || left != 0 || r.load().Files[0].State != work.FileDelivered {
		t.Fatalf("the next pass: settled %d left %d err %v", settled, left, err)
	}
}

// TestInboxRunReceivesWhatWasPendingAtTheStart: the loop of the inbox passes at once, so a file that was pending when the program stopped is
// taken at its start, without waiting for a timer.
func TestInboxRunReceivesWhatWasPendingAtTheStart(t *testing.T) {
	r := newE2ERig(t, 50<<20)
	defer r.close()
	r.accept("t1", "item-t1", "x", r.facts(e2eFileA, "a.txt", "text/plain", []byte("abc")))
	r.restart()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); r.inbox().Run(ctx) }()
	deadline := time.Now().Add(5 * time.Second)
	for r.load().Files[0].State != work.FileDelivered {
		if time.Now().After(deadline) {
			t.Fatal("the file was not received at the start")
		}
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	<-done
}

// TestFilesBeyondTheBudgetOfTheTurnAreNamedByID: the copies of a turn stop at its budget, in the order of the layer; the files left out
// are named by id in the note of the prompt and stay readable by id.
func TestFilesBeyondTheBudgetOfTheTurnAreNamedByID(t *testing.T) {
	r := newE2ERig(t, 1000)
	defer r.close()
	a := r.facts(e2eFileA, "one.txt", "text/plain", text(600, 'a'))
	b := r.facts(e2eFileB, "two.txt", "text/plain", text(600, 'b'))
	r.accept("t1", "item-t1", "two files", a, b)
	if _, _, err := r.inbox().Pass(context.Background()); err != nil {
		t.Fatal(err)
	}
	request := r.start("a1")
	w, env := r.turnFiles(request)
	session := filepath.Join(t.TempDir(), "tools")
	_ = os.MkdirAll(session, 0o700)
	staged := w.Stage(context.Background(), env, &orch.WorkspaceProfile{Mode: workbridgev1.WorkspaceWrite, Folder: t.TempDir(), Session: session}, t.TempDir(), 1<<20)
	if _, err := os.Stat(filepath.Join(session, "attachments", e2eFileA+"-one.txt")); err != nil {
		t.Fatalf("the first file has no copy: %v", err)
	}
	if _, err := os.Stat(filepath.Join(session, "attachments", e2eFileB+"-two.txt")); err == nil {
		t.Fatal("the second file went over the budget of the turn")
	}
	if !strings.Contains(staged.Note, e2eFileB) || strings.Contains(staged.Note, e2eFileA) || !strings.Contains(staged.Note, "read_attachment") {
		t.Fatalf("note %q", staged.Note)
	}
	got := w.ReadBytes(context.Background(), env, ports.WorkParticipantCall{Operation: workskillv1.OperationRead, Args: readCall(t, e2eFileB)}, e2eRead(t, r, env, e2eFileB))
	if !strings.Contains(string(got.Data), "bbbbbbbb") {
		t.Fatalf("the file beyond the budget is not readable by id: %+v", got)
	}
}

// TestTurnWithoutAFolderGetsNoCopiesButTheImageAndTheIds: a turn of a participant with no folder (mode none, the cooperator and the
// representative) has no session to copy into and no tool that could read a copy: its files are named by id for the tool of the work core,
// and the image of the incoming message still goes to the model.
func TestTurnWithoutAFolderGetsNoCopiesButTheImageAndTheIds(t *testing.T) {
	r := newE2ERig(t, 50<<20)
	defer r.close()
	r.accept("t1", "item-t1", "x", r.facts(e2eFileA, "a.txt", "text/plain", []byte("abc")), r.facts(e2eFileB, "p.png", "image/png", []byte("png")))
	if _, _, err := r.inbox().Pass(context.Background()); err != nil {
		t.Fatal(err)
	}
	w, env := r.turnFiles(r.start("a1"))
	staged := w.Stage(context.Background(), env, &orch.WorkspaceProfile{Mode: workbridgev1.WorkspaceNone}, t.TempDir(), 1<<20)
	if !strings.Contains(staged.Note, e2eFileA) || !strings.Contains(staged.Note, e2eFileB) || len(staged.Prepared) != 1 {
		t.Fatalf("note %q, prepared %+v", staged.Note, staged.Prepared)
	}
	staged.Release()
	// With no profile at all (no grant of a folder) the files are named by id the same way.
	if again := w.Stage(context.Background(), env, nil, t.TempDir(), 1<<20); !strings.Contains(again.Note, e2eFileA) {
		t.Fatalf("without a profile: %q", again.Note)
	}
	// A turn that cannot take the image within its input budget still gets the text and the ids.
	if small := w.Stage(context.Background(), env, nil, t.TempDir(), 5); len(small.Prepared) != 0 {
		t.Fatalf("an image beyond the input budget: %+v", small.Prepared)
	}
}

// TestATurnWithoutAFolderGetsCopiesInTheAreaOfItsTurn: a turn without a folder whose host made the area of its turn (O3 of 25
// November) gets the delivered files copied into it, where the tools of its role read them; asked for by id, an image still comes to
// the model as an image block, since its CLI cannot open a copy, and another binary file is copied and named by its path in the area.
func TestATurnWithoutAFolderGetsCopiesInTheAreaOfItsTurn(t *testing.T) {
	r := newE2ERig(t, 50<<20)
	defer r.close()
	pdf := append([]byte("%PDF-1.4\x00"), text(100, 'a')...)
	png := []byte("\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR")
	r.accept("t1", "item-t1", "договор и скан", r.facts(e2eFileA, "договор.pdf", "application/pdf", pdf), r.facts(e2eFileB, "p.png", "image/png", png))
	if _, _, err := r.inbox().Pass(context.Background()); err != nil {
		t.Fatal(err)
	}
	w, env := r.turnFiles(r.start("a1"))
	session := filepath.Join(t.TempDir(), "tools")
	if err := os.MkdirAll(session, 0o700); err != nil {
		t.Fatal(err)
	}
	staged := w.Stage(context.Background(), env, &orch.WorkspaceProfile{Mode: workbridgev1.WorkspaceNone, Session: session}, t.TempDir(), 1<<20)
	if strings.Contains(staged.Note, e2eFileA) || strings.Contains(staged.Note, e2eFileB) {
		t.Fatalf("a file was left without a copy: %q", staged.Note)
	}
	copied, err := os.ReadFile(filepath.Join(session, work.AttachmentPath(e2eFileA, "договор.pdf")))
	if err != nil || string(copied) != string(pdf) {
		t.Fatalf("the copy in the area: %d bytes, %v", len(copied), err)
	}
	image := w.ReadBytes(context.Background(), env, ports.WorkParticipantCall{Operation: workskillv1.OperationRead, Args: readCall(t, e2eFileB)}, e2eRead(t, r, env, e2eFileB))
	if image.Status != string(workskillv1.StatusApplied) || image.Image == nil || image.Image.MIME != "image/png" {
		t.Fatalf("an image by id: %+v", image)
	}
	got := w.ReadBytes(context.Background(), env, ports.WorkParticipantCall{Operation: workskillv1.OperationRead, Args: readCall(t, e2eFileA)}, e2eRead(t, r, env, e2eFileA))
	var data struct {
		Path string `json:"path"`
		Note string `json:"note"`
	}
	if got.Status != string(workskillv1.StatusApplied) || json.Unmarshal(got.Data, &data) != nil || data.Path == "" || !strings.Contains(data.Note, "tools of your role") {
		t.Fatalf("a binary file by id: %+v", got)
	}
	if body, err := os.ReadFile(filepath.Join(session, data.Path)); err != nil || string(body) != string(pdf) {
		t.Fatalf("the copy at %q: %v", data.Path, err)
	}
	staged.Release()
}

// TestDestinationReplacedByALinkIsRefused: an agent that replaced attachments/ with a link before the turn gets no copy, the target of the
// link is never written, and the files stay available by id.
func TestDestinationReplacedByALinkIsRefused(t *testing.T) {
	r := newE2ERig(t, 50<<20)
	defer r.close()
	r.accept("t1", "item-t1", "x", r.facts(e2eFileA, "a.txt", "text/plain", []byte("abc")))
	if _, _, err := r.inbox().Pass(context.Background()); err != nil {
		t.Fatal(err)
	}
	request := r.start("a1")
	w, env := r.turnFiles(request)
	session := filepath.Join(t.TempDir(), "tools")
	outside := t.TempDir()
	if err := os.MkdirAll(session, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(session, "attachments")); err != nil {
		t.Fatal(err)
	}
	staged := w.Stage(context.Background(), env, &orch.WorkspaceProfile{Mode: workbridgev1.WorkspaceRead, Folder: t.TempDir(), Session: session}, t.TempDir(), 1<<20)
	if entries, _ := os.ReadDir(outside); len(entries) != 0 {
		t.Fatalf("something was written through the link: %v", entries)
	}
	if link, err := os.Readlink(filepath.Join(session, "attachments")); err != nil || link != outside {
		t.Fatalf("the link was changed: %q, %v", link, err)
	}
	if !strings.Contains(staged.Note, e2eFileA) {
		t.Fatalf("the file is not named by id: %q", staged.Note)
	}
}

func readCall(t *testing.T, id string) json.RawMessage {
	t.Helper()
	raw, err := json.Marshal(workskillv1.ReadArgs{RequestID: "read-" + id, Operation: "read_attachment", SourceID: id})
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// e2eRead asks the work core to read a file for the attempt: the answer of the core, before the host adds the bytes.
func e2eRead(t *testing.T, r *e2eRig, env ports.Envelope, id string) ports.WorkParticipantResponse {
	t.Helper()
	resp, err := e2eCaller{skills: r.skills}.ParticipantCall(context.Background(), e2eAttemptBinding(env), ports.WorkParticipantCall{RequestID: "read-" + id, Operation: workskillv1.OperationRead, Args: readCall(t, id)})
	if err != nil {
		t.Fatal(err)
	}
	return resp
}

// readTextBytes is the bound of the text one read of a file returns.
const readTextBytes = 32 << 10

// TestReadAttachmentToolRightsAndLimits: a participant reads a text file of a text it is shown as text, a long file is cut with the cut
// marked, a binary file is refused with its name, type and size, a pending file is refused, and a file of a text the participant is not
// shown is refused by the work core before this computer reads anything.
func TestReadAttachmentToolRightsAndLimits(t *testing.T) {
	r := newE2ERig(t, 50<<20)
	defer r.close()
	long := text(readTextBytes+500, 'x')
	txt := r.facts(e2eFileA, "long.txt", "text/plain", long)
	bin := r.facts(e2eFileB, "data.bin", "application/octet-stream", []byte{1, 2, 0, 3, 4, 5})
	r.accept("t1", "item-t1", "shown", txt, bin)
	other := r.facts(e2eFileC, "other.txt", "text/plain", []byte("not for you"))
	r.accept("t2", "item-t2", "another task", other)
	pend := r.facts(e2eFileD, "late.txt", "text/plain", []byte("later"))
	r.accept("t3", "item-t3", "pending one", pend)
	// Only the files of t1 and t2 are fetched; t3's file stays pending.
	r.client.fail[e2eFileD] = io.ErrUnexpectedEOF
	if _, _, err := r.inbox().Pass(context.Background()); err != nil {
		t.Fatal(err)
	}
	request := r.start("a1") // the first ready item of bob: t1
	if got := r.load().Attempts[0].ItemID; got != "item-t1" {
		t.Fatalf("the attempt is for %s", got)
	}
	w, env := r.turnFiles(request)
	read := func(id string) ports.WorkParticipantResponse {
		return w.ReadBytes(context.Background(), env, ports.WorkParticipantCall{Operation: workskillv1.OperationRead, Args: readCall(t, id)}, e2eRead(t, r, env, id))
	}

	got := read(e2eFileA)
	var shown struct {
		Text       string `json:"text"`
		Truncated  bool   `json:"truncated"`
		ShownBytes int    `json:"shown_bytes"`
		TotalBytes int64  `json:"total_bytes"`
	}
	if err := json.Unmarshal(got.Data, &shown); err != nil || got.Status != string(workskillv1.StatusApplied) || !shown.Truncated || shown.ShownBytes != readTextBytes || shown.TotalBytes != int64(len(long)) || len(shown.Text) != readTextBytes {
		t.Fatalf("a long text file: status %s code %s, shown %d of %d, truncated %v, text %d bytes, err %v", got.Status, got.Code, shown.ShownBytes, shown.TotalBytes, shown.Truncated, len(shown.Text), err)
	}
	got = read(e2eFileB)
	if got.Status != string(workskillv1.StatusRefused) || got.Code != "binary_not_readable" || !strings.Contains(got.Message, "data.bin") || !strings.Contains(got.Message, "application/octet-stream") || !strings.Contains(got.Message, "6 bytes") {
		t.Fatalf("a binary file: %+v", got)
	}
	got = read(e2eFileC)
	if got.Status != string(workskillv1.StatusRefused) || got.Code != "not_found" || strings.Contains(string(got.Data), "not for you") {
		t.Fatalf("a file of a text that is not shown: %+v", got)
	}
	got = read("00000000-0000-4000-8000-0000000000ff")
	if got.Status != string(workskillv1.StatusRefused) {
		t.Fatalf("an unknown file: %+v", got)
	}
	listArgs, _ := json.Marshal(workskillv1.ReadArgs{RequestID: "list-all", Operation: "list_attachments"})
	listed, err := e2eCaller{skills: r.skills}.ParticipantCall(context.Background(), e2eAttemptBinding(env), ports.WorkParticipantCall{RequestID: "list-all", Operation: workskillv1.OperationRead, Args: listArgs})
	var page struct{ Attachments []struct{ ID string } }
	if err != nil || json.Unmarshal(listed.Data, &page) != nil || len(page.Attachments) != 2 {
		t.Fatalf("the list of the attempt: %v, %v, %d files", err, listed.Status, len(page.Attachments))
	}
}

// turnFilesWithDelivery is the service of the files of a turn on a computer whose transfer is wired to its inbox, as cmd/hostworker wires it:
// a turn that starts with a file pending asks the inbox to receive it and waits up to wait.
func (r *e2eRig) turnFilesWithDelivery(request string, wait time.Duration) (*hostworker.WorkTurnFiles, ports.Envelope) {
	r.t.Helper()
	tr := r.transfer()
	in, err := hostworker.NewWorkFileInbox(e2eCore{store: r.store, cmd: r.cmd}, tr, slog.New(slog.DiscardHandler))
	if err != nil {
		r.t.Fatal(err)
	}
	tr.SetDelivery(in, wait)
	caller := e2eCaller{skills: r.skills}
	env := ports.Envelope{AttemptID: "host-" + request, Fence: 1, HostGeneration: 1}
	env.Payload.WorkAttempt = &workskillv1.AttemptRef{WorkID: e2eWork, ExecutionRequestID: request}
	env.Payload.WorkSkillNames = coreports.WorkParticipantSkillsV1()
	if _, err := caller.OpenParticipant(context.Background(), e2eAttemptBinding(env), coreports.WorkParticipantSkillsVersionV1, env.Payload.WorkSkillNames); err != nil {
		r.t.Fatal(err)
	}
	return hostworker.NewWorkTurnFiles(tr, caller, slog.New(slog.DiscardHandler)), env
}

// TestImageStillPendingAtTheStartOfTheTurnReachesTheModel: the turn starts before the inbox took the image of the incoming message (the
// scheduler runs every second and the inbox every five): the start of the turn asks the inbox to receive it and waits for the outcome, so the
// image goes to the model with the message; and a file that does not arrive within the window is named as not delivered yet, the text goes on.
func TestImageStillPendingAtTheStartOfTheTurnReachesTheModel(t *testing.T) {
	r := newE2ERig(t, 50<<20)
	defer r.close()
	r.accept("t1", "item-t1", "look at this", r.facts(e2eFileB, "p.png", "image/png", []byte("\x89PNG-late")), r.facts(e2eFileA, "n.txt", "text/plain", []byte("note")))
	request := r.start("a1")
	if len(r.load().PendingFiles()) != 2 {
		t.Fatal("the files are not pending at the start of the turn")
	}
	w, env := r.turnFilesWithDelivery(request, 5*time.Second)
	staged := w.Stage(context.Background(), env, &orch.WorkspaceProfile{Mode: workbridgev1.WorkspaceNone}, t.TempDir(), 1<<20)
	if len(staged.Prepared) != 1 || staged.Prepared[0].ImageMIME != "image/png" {
		t.Fatalf("the image that was pending at the start: %+v, note %q", staged.Prepared, staged.Note)
	}
	if len(r.load().PendingFiles()) != 0 || r.load().Files[0].State != work.FileDelivered {
		t.Fatalf("the files were not settled: %+v", r.load().Files)
	}
	if strings.Contains(staged.Note, "not delivered") {
		t.Fatalf("every file arrived: note %q", staged.Note)
	}

	// A file Core cannot serve in time: the turn goes on with its text, and the file is named.
	r2 := newE2ERig(t, 50<<20)
	defer r2.close()
	r2.accept("t1", "item-t1", "the text stays", r2.facts(e2eFileA, "a.png", "image/png", []byte("png")))
	r2.client.fail[e2eFileA] = io.ErrUnexpectedEOF
	w2, env2 := r2.turnFilesWithDelivery(r2.start("a1"), 300*time.Millisecond)
	late := w2.Stage(context.Background(), env2, nil, t.TempDir(), 1<<20)
	if len(late.Prepared) != 0 || !strings.Contains(late.Note, "not delivered to this computer yet") || !strings.Contains(late.Note, e2eFileA) {
		t.Fatalf("a file that did not arrive: prepared %d, note %q", len(late.Prepared), late.Note)
	}
	if r2.load().Messages[0].Text != "the text stays" || len(r2.load().PendingFiles()) != 1 {
		t.Fatal("the text or the pending state was touched by the failed file")
	}
}

// TestOpeningAFileByIDCopiesItIntoTheSessionOfTheTurn: a binary file beyond the budget of the copies of the start, asked for by id, is copied
// into the pinned session of the turn (the older copies give way within the budget) and its path is returned; a turn with no folder gets
// an honest refusal with the name, type and size.
func TestOpeningAFileByIDCopiesItIntoTheSessionOfTheTurn(t *testing.T) {
	r := newE2ERig(t, 1000)
	defer r.close()
	pdfA := append([]byte("%PDF-1.4\x00"), text(590, 'a')...)
	pdfB := append([]byte("%PDF-1.4\x00"), text(590, 'b')...)
	r.accept("t1", "item-t1", "two documents", r.facts(e2eFileA, "one.pdf", "application/pdf", pdfA), r.facts(e2eFileB, "two.pdf", "application/pdf", pdfB))
	if _, _, err := r.inbox().Pass(context.Background()); err != nil {
		t.Fatal(err)
	}
	w, env := r.turnFiles(r.start("a1"))
	session := filepath.Join(t.TempDir(), "tools")
	_ = os.MkdirAll(session, 0o700)
	staged := w.Stage(context.Background(), env, &orch.WorkspaceProfile{Mode: workbridgev1.WorkspaceRead, Folder: t.TempDir(), Session: session}, t.TempDir(), 1<<20)
	if !strings.Contains(staged.Note, e2eFileB) && !strings.Contains(staged.Note, e2eFileA) {
		t.Fatalf("one of the two files must be left without a copy: %q", staged.Note)
	}
	left := e2eFileB
	if strings.Contains(staged.Note, e2eFileA) {
		left = e2eFileA
	}
	got := w.ReadBytes(context.Background(), env, ports.WorkParticipantCall{Operation: workskillv1.OperationRead, Args: readCall(t, left)}, e2eRead(t, r, env, left))
	var data struct {
		Path string `json:"path"`
	}
	if got.Status != string(workskillv1.StatusApplied) || json.Unmarshal(got.Data, &data) != nil || data.Path == "" {
		t.Fatalf("the file beyond the budget by id: %+v", got)
	}
	name, want := "two.pdf", pdfB
	if left == e2eFileA {
		name, want = "one.pdf", pdfA
	}
	copyPath := filepath.Join(session, work.AttachmentPath(left, name))
	if data.Path != copyPath {
		t.Fatalf("the copy must be in the pinned session at %q, got %q", copyPath, data.Path)
	}
	body, err := os.ReadFile(copyPath)
	if err != nil || string(body) != string(want) {
		t.Fatalf("the copy at %q: %d bytes, %v", data.Path, len(body), err)
	}
	staged.Release()
	if _, err := os.Stat(copyPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("the copy made at the request stays after the end of the turn")
	}
	// A read after the end of the turn copies nothing.
	if after := w.ReadBytes(context.Background(), env, ports.WorkParticipantCall{Operation: workskillv1.OperationRead, Args: readCall(t, left)}, e2eRead(t, r, env, left)); after.Status != string(workskillv1.StatusRefused) {
		t.Fatalf("a read after the release: %+v", after)
	}

	// A turn without a folder (the cooperator): nothing to copy into.
	_ = w.Stage(context.Background(), env, &orch.WorkspaceProfile{Mode: workbridgev1.WorkspaceNone}, t.TempDir(), 1<<20)
	refused := w.ReadBytes(context.Background(), env, ports.WorkParticipantCall{Operation: workskillv1.OperationRead, Args: readCall(t, e2eFileA)}, e2eRead(t, r, env, e2eFileA))
	if refused.Status != string(workskillv1.StatusRefused) || refused.Code != "binary_not_readable" || !strings.Contains(refused.Message, "one.pdf") || !strings.Contains(refused.Message, "application/pdf") || !strings.Contains(refused.Message, "599 bytes") || !strings.Contains(refused.Message, "participants that work in a folder") {
		t.Fatalf("a turn without a folder: %+v", refused)
	}
}

// TestLongNameOfWideLettersIsAcceptedWithItsMessage: a name of 130 Cyrillic letters and ".txt" is 264 bytes and 134 characters; the command
// that carries it is accepted with its text, the file is received, and the copy in the session has a name the file system takes.
func TestLongNameOfWideLettersIsAcceptedWithItsMessage(t *testing.T) {
	r := newE2ERig(t, 50<<20)
	defer r.close()
	name := strings.Repeat("ж", 130) + ".txt"
	r.accept("t1", "item-t1", "the text of the message", r.facts(e2eFileA, name, "text/plain", []byte("content")))
	st := r.load()
	if len(st.Messages) != 1 || st.Messages[0].Text != "the text of the message" || len(st.Files) != 1 || st.Files[0].Name != name {
		t.Fatalf("the message with the long name: %+v", st.Files)
	}
	if _, _, err := r.inbox().Pass(context.Background()); err != nil {
		t.Fatal(err)
	}
	w, env := r.turnFiles(r.start("a1"))
	session := filepath.Join(t.TempDir(), "tools")
	_ = os.MkdirAll(session, 0o700)
	staged := w.Stage(context.Background(), env, &orch.WorkspaceProfile{Mode: workbridgev1.WorkspaceRead, Folder: t.TempDir(), Session: session}, t.TempDir(), 1<<20)
	defer staged.Release()
	entries, err := os.ReadDir(filepath.Join(session, "attachments"))
	if err != nil || len(entries) != 1 || len(entries[0].Name()) > 255 || !strings.HasSuffix(entries[0].Name(), ".txt") {
		t.Fatalf("the copy: %v, %v", entries, err)
	}
	if want := work.AttachmentPath(e2eFileA, name); filepath.Join(session, want) != filepath.Join(session, "attachments", entries[0].Name()) {
		t.Fatalf("the data layer names %q, the copy is %q", want, entries[0].Name())
	}
	if copied, err := os.ReadFile(filepath.Join(session, "attachments", entries[0].Name())); err != nil || string(copied) != "content" {
		t.Fatalf("the bytes of the copy: %q, %v", copied, err)
	}
}

// TestLateImageAfterATemporaryFailureStillReachesTheModel: the first pass of the delivery ends with a temporary failure and leaves the image
// pending; the turn does not give up after that one pass, it repeats the pass within its window, so the image goes to the model with the message.
func TestLateImageAfterATemporaryFailureStillReachesTheModel(t *testing.T) {
	r := newE2ERig(t, 50<<20)
	defer r.close()
	r.accept("t1", "item-t1", "look at this", r.facts(e2eFileB, "p.png", "image/png", []byte("\x89PNG-late")))
	r.client.failOnce[e2eFileB] = io.ErrUnexpectedEOF
	w, env := r.turnFilesWithDelivery(r.start("a1"), 10*time.Second)
	staged := w.Stage(context.Background(), env, &orch.WorkspaceProfile{Mode: workbridgev1.WorkspaceNone}, t.TempDir(), 1<<20)
	if len(staged.Prepared) != 1 || staged.Prepared[0].ImageMIME != "image/png" {
		t.Fatalf("the image after a temporary failure: %+v, note %q", staged.Prepared, staged.Note)
	}
	if len(r.load().PendingFiles()) != 0 {
		t.Fatalf("the file stayed pending: %+v", r.load().Files)
	}
}

// TestLateImageOfATurnWithoutAFolderIsReadAsAnImage: an image that arrived after the turn began is read by id by a participant that has no
// folder (the cooperator, a representative): the answer carries the image itself, with the type taken from its bytes, within 5 MiB; a file
// that only claims to be an image, and an image over the bound, are refused honestly with their name, type and size.
func TestLateImageOfATurnWithoutAFolderIsReadAsAnImage(t *testing.T) {
	r := newE2ERig(t, 50<<20)
	defer r.close()
	png := append([]byte("\x89PNG\r\n\x1a\n"), text(300, 'p')...)
	fake := text(300, 'f')
	big := append([]byte("\x89PNG\r\n\x1a\n"), text(5<<20, 'b')...)
	r.accept("t1", "item-t1", "pictures", r.facts(e2eFileA, "real.png", "image/png", png), r.facts(e2eFileB, "claims.png", "image/png", fake), r.facts(e2eFileC, "big.png", "image/png", big))
	w, env := r.turnFiles(r.start("a1"))
	// The files arrive after the turn began.
	if _, _, err := r.inbox().Pass(context.Background()); err != nil {
		t.Fatal(err)
	}
	read := func(id string) ports.WorkParticipantResponse {
		return w.ReadBytes(context.Background(), env, ports.WorkParticipantCall{Operation: workskillv1.OperationRead, Args: readCall(t, id)}, e2eRead(t, r, env, id))
	}
	got := read(e2eFileA)
	if got.Status != string(workskillv1.StatusApplied) || got.Image == nil || got.Image.MIME != "image/png" || !bytes.Equal(got.Image.Data, png) {
		t.Fatalf("a real image of a turn without a folder: status %s code %s, image %+v", got.Status, got.Code, got.Image)
	}
	if bytes.Contains(got.Data, png) {
		t.Fatal("the bytes of the image are in the text of the answer")
	}
	for _, id := range []string{e2eFileB, e2eFileC} {
		got = read(id)
		if got.Status != string(workskillv1.StatusRefused) || got.Code != "binary_not_readable" || got.Image != nil {
			t.Fatalf("file %s: %+v", id, got)
		}
	}
}
