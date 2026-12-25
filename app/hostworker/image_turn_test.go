package hostworker_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	orch "github.com/shanja-glinka/agent-threads/services/main/internal/domain/orchestration"
	coreports "github.com/shanja-glinka/agent-threads/services/main/internal/ports"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workskillv1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/hostworker"
)

// screenshot is the base64 of a PNG-sized payload: what a CLI would put in a diagnostic if it echoed an image.
func screenshot() string {
	return base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{0x89, 'P', 'N', 'G', 1, 2, 3, 4, 5, 6, 7, 8}, 400))
}

// imageCLI keeps the turn of a Work attempt and answers with result.
type imageCLI struct {
	*cli
	mu     *sync.Mutex
	turn   *ports.Turn
	result ports.TurnResult
	// during, when set, runs inside the turn, as the CLI calling its tools.
	during *duringHook
}

// duringHook is what a CLI does inside its turn; it is filled once the worker and its tool server exist.
type duringHook struct{ fn func(context.Context) }

func (c imageCLI) Probe(context.Context) (ports.Capabilities, error) {
	return ports.Capabilities{Executor: "codex", BinaryDigest: "d1", Features: []string{"mcp:per-job"}}, nil
}

func (c imageCLI) ProbeWorkspace(context.Context, string, string, []string) (orch.CanaryReport, error) {
	return orch.CanaryReport{}, nil
}

func (c imageCLI) RunWorkspace(ctx context.Context, turn ports.Turn, _ orch.WorkspaceProfile, _ chan<- ports.TurnEvent) (ports.TurnResult, error) {
	c.l.log("spawn")
	c.mu.Lock()
	*c.turn = turn
	c.mu.Unlock()
	if c.during != nil && c.during.fn != nil {
		c.during.fn(ctx)
	}
	if c.result.RawText == "" {
		return ports.TurnResult{RawText: "done"}, nil
	}
	return c.result, nil
}

// anyCatalogCaller opens the binding of either catalog and tells whether the role of the attempt holds an image tool.
type anyCatalogCaller struct {
	participantCaller
	roleImages bool
	mu         sync.Mutex
	args       []string
}

// ParticipantCall keeps the arguments the work core would store.
func (c *anyCatalogCaller) ParticipantCall(ctx context.Context, binding ports.WorkParticipantBinding, call ports.WorkParticipantCall) (ports.WorkParticipantResponse, error) {
	c.mu.Lock()
	c.args = append(c.args, string(call.Args))
	c.mu.Unlock()
	return c.participantCaller.ParticipantCall(ctx, binding, call)
}

func (c *anyCatalogCaller) OpenParticipant(context.Context, ports.WorkParticipantBinding, string, []string) ([]ports.WorkParticipantReceiptNotice, error) {
	return nil, nil
}

func (c *anyCatalogCaller) OpenParticipantSchema(context.Context, ports.WorkParticipantBinding, string, []string) (ports.WorkParticipantOpened, error) {
	return ports.WorkParticipantOpened{RoleImageOutput: c.roleImages}, nil
}

func (c *anyCatalogCaller) RoleToolCall(context.Context, ports.WorkParticipantBinding, ports.WorkRoleToolCall) (ports.WorkParticipantResponse, error) {
	return ports.WorkParticipantResponse{}, nil
}

// roleFactory serves the participant server with and without the role tool.
type roleFactory struct{ participantFactory }

func (f *roleFactory) StartWithRoleTools(ctx context.Context, call func(context.Context, ports.WorkParticipantCall) (ports.WorkParticipantResponse, error), _ func(context.Context, ports.WorkRoleToolCall) (ports.WorkParticipantResponse, error)) (ports.WorkParticipantToolSession, error) {
	return f.Start(ctx, call)
}

// imageWorker is a host with one Work attempt to run: its core returns typed role-tool images when coreImages is set, and the core says the role of
// the attempt holds an image tool when roleImages is set. jr keeps every receipt the host journals.
func imageWorker(t *testing.T, exec imageCLI, coreImages, roleImages bool, jr *keptJournal) (*hostworker.Worker, *link) {
	t.Helper()
	w, l, _, _ := imageWorkerWith(t, exec, coreImages, roleImages, jr)
	return w, l
}

// imageWorkerWith is imageWorker that also returns the work core caller and the tool server factory of the host.
func imageWorkerWith(t *testing.T, exec imageCLI, coreImages, roleImages bool, jr *keptJournal) (*hostworker.Worker, *link, *anyCatalogCaller, *roleFactory) {
	t.Helper()
	l := exec.l
	caller := &anyCatalogCaller{roleImages: roleImages}
	caller.l = l
	factory := &roleFactory{participantFactory{l: l}}
	w := hostworker.New(l, hostworker.Config{
		HostID: "h", StateRoot: t.TempDir(), Journal: jr, Executors: map[string]ports.CLIExecutor{"codex": exec},
		Principals: []ports.PrincipalInfo{{ID: "h-codex", Provider: "codex", AuthMode: "cli_login", Executors: []string{"codex"}}}, Credentials: credentials{},
		Now: func() time.Time { return time.Unix(0, generation) }, Work: &hostworker.WorkHost{ProbeRoot: t.TempDir()},
		WorkCore: func() hostworker.WorkCoreState {
			return hostworker.WorkCoreState{Enabled: true, Live: true, ImageOutput: coreImages}
		},
		WorkParticipantCaller: caller, WorkParticipantTools: factory,
	}, slog.New(slog.DiscardHandler))
	w.Probe(t.Context())
	if err := w.Register(t.Context()); err != nil {
		t.Fatal(err)
	}
	return w, l, caller, factory
}

func workEnvelope(names []string) ports.Envelope {
	env := envelope()
	env.Authority.Origin, env.Authority.PersonalHostID, env.Authority.PersonalWorkerGeneration = orch.OriginCoreWork.Scope(), "h", 1
	env.Authority.WorkspaceMode = "none"
	env.Authority.RequesterID, env.Authority.BudgetOwnerID = "owner", "owner"
	env.Payload.WorkAttempt = &coreports.WorkAttemptRef{WorkID: "work#1", ExecutionRequestID: "request#1"}
	env.Payload.WorkSkillNames = names
	return env
}

// keptJournal is the journal of the host that keeps a copy of every receipt it was given, acknowledged or not.
type keptJournal struct {
	*memoryJournal
	mu  sync.Mutex
	all []orch.Receipt
}

func (j *keptJournal) Put(ctx context.Context, r orch.Receipt) error {
	j.mu.Lock()
	j.all = append(j.all, r)
	j.mu.Unlock()
	return j.memoryJournal.Put(ctx, r)
}

func (j *keptJournal) kept(kind orch.ReceiptKind) []string {
	j.mu.Lock()
	defer j.mu.Unlock()
	var out []string
	for _, r := range j.all {
		if r.Kind == kind {
			out = append(out, string(r.Body))
		}
	}
	return out
}

// E1: the image allowance of a Work attempt follows what the attempt can actually return. The plain catalog, a role with text tools only (even with
// the tools of version 2 and a core that returns typed images), and an image tool of a core that returns no typed image leave a text turn with the
// old limit and its session; only a role tool that declares the PNG result, on a core that returns it, makes an image turn.
func TestWorkAttemptGetsTheImageAllowanceOnlyWhereAnImageCanBeReturned(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		names                  []string
		coreImages, roleImages bool
		want                   bool
	}{
		"plain catalog":                           {workskillv1.SkillNamesV1(), false, false, false},
		"plain catalog, core and role images":     {workskillv1.SkillNamesV1(), true, true, false},
		"role tools, text only, core with images": {workskillv1.SkillNamesV2(), true, false, false},
		"role image tool, core without images":    {workskillv1.SkillNamesV2(), false, true, false},
		"role image tool, core with images":       {workskillv1.SkillNamesV2(), true, true, true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var turn ports.Turn
			exec := imageCLI{cli: &cli{l: &link{}, digest: "d1"}, mu: &sync.Mutex{}, turn: &turn}
			w, l := imageWorker(t, exec, tc.coreImages, tc.roleImages, &keptJournal{memoryJournal: journal(t)})
			w.Handle(t.Context(), workEnvelope(tc.names))
			if turn.WorkSkillMCPAddress == "" {
				t.Fatalf("the CLI did not run with the participant server: %v", kinds(l))
			}
			if turn.WorkToolImages != tc.want || turn.AdmitsToolImages() != tc.want || turn.NoSessionPersistence() != tc.want {
				t.Fatalf("WorkToolImages = %v, no session file = %v, want %v", turn.WorkToolImages, turn.NoSessionPersistence(), tc.want)
			}
			if got := turn.ImageAllowance() > 0; got != tc.want {
				t.Fatalf("image allowance %d, want one: %v", turn.ImageAllowance(), tc.want)
			}
			if turn.ProcessOutputLimit() != ports.MinTurnOutputBytes {
				t.Fatalf("text limit = %d, want the old one", turn.ProcessOutputLimit())
			}
		})
	}
}

// E8, E11: the successful answer of a turn that could see an image reaches Core without image data: the result receipt the host journals and sends
// carries neither a data URL (hidden by JSON escapes or percent escapes) nor a bare image the answer repeated, in its raw text or in its structured
// output, and keeps every other value, a SHA-512 hex digest included. A text turn's answer is untouched.
func TestImageTurnAnswerReachesCoreWithoutImageData(t *testing.T) {
	t.Parallel()
	shot := screenshot()
	pixel := "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAAAAAA6fptVAAAAD0lEQVR4nAACAP3/AgADAAAGAAMh/KwGAAAAAElFTkSuQmCC"
	const sha512 = "cf83e1357eefb8bdf1542850d66d8007d620e4050b5715dc83f4a921d36ce9ce47d0d13c5d85f2b0ff8318d2877eec2f63b931bd47417a81a538327af927da3e"
	answer := `{"digest":"two chats read","hash":"` + sha512 + `","shot":"data:image/png;base64,` + shot + `","pixel":"` + pixel +
		`","escaped":"d\u0061ta:image\u002fpng;base64,\u0069` + strings.ReplaceAll(pixel[1:], "/", "\\/") + `","percent":"data%3Aimage%2Fpng%3Bbase64%2C` + pixel + `"}`
	for name, images := range map[string]bool{"image turn": true, "text turn": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var turn ports.Turn
			exec := imageCLI{cli: &cli{l: &link{}, digest: "d1"}, mu: &sync.Mutex{}, turn: &turn, result: ports.TurnResult{RawText: answer, Output: json.RawMessage(answer)}}
			jr := &keptJournal{memoryJournal: journal(t)}
			w, l := imageWorker(t, exec, true, images, jr)
			w.Handle(t.Context(), workEnvelope(workskillv1.SkillNamesV2()))
			journaled := jr.kept(orch.ReceiptResult)
			var sent []string
			l.mu.Lock()
			for _, r := range l.receipts {
				if r.Kind == orch.ReceiptResult {
					sent = append(sent, string(r.Body))
				}
			}
			l.mu.Unlock()
			if len(journaled) != 1 || len(sent) != 1 {
				t.Fatalf("result receipts: journaled %d, sent %d; calls %v", len(journaled), len(sent), kinds(l))
			}
			for what, body := range map[string]string{"journaled": journaled[0], "sent": sent[0]} {
				var receipt struct {
					Output  json.RawMessage `json:"output"`
					RawText string          `json:"rawText"`
				}
				if err := json.Unmarshal([]byte(body), &receipt); err != nil {
					t.Fatal(err)
				}
				for field, value := range map[string]string{"raw text": receipt.RawText, "output": string(receipt.Output)} {
					var decoded map[string]string
					if err := json.Unmarshal([]byte(value), &decoded); err != nil {
						t.Fatalf("%s %s is no JSON: %v", what, field, err)
					}
					all := decoded["shot"] + decoded["pixel"] + decoded["escaped"] + decoded["percent"]
					carries := strings.Contains(all, shot[:80]) || strings.Contains(all, pixel[1:24]) || strings.Contains(strings.ToLower(all), "data:image") ||
						strings.Contains(strings.ToLower(all), "data%3aimage")
					if carries == images {
						t.Fatalf("%s %s of the %s carries image data: %t (%.300s)", what, field, name, carries, value)
					}
					if decoded["digest"] != "two chats read" || decoded["hash"] != sha512 {
						t.Fatalf("%s %s lost an ordinary value: %.300s", what, field, value)
					}
				}
			}
		})
	}
}

// E9: what an image turn sends to the work core in a Work skill call (a staged handoff, a message) holds no image data, however the agent escaped it;
// the work core stores what it gets (worksqlite TestImageDataOfAnImageTurnNeverReachesTheWorkStore). A text turn's call goes as it was.
func TestImageTurnWorkCallsReachTheWorkCoreWithoutImageData(t *testing.T) {
	t.Parallel()
	pixel := "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAAAAAA6fptVAAAAD0lEQVR4nAACAP3/AgADAAAGAAMh/KwGAAAAAElFTkSuQmCC"
	args := `{"request_id":"p1","action":{"action":"continue","handoff":{"done":"read; d\u0061ta:image\u002fpng;base64,` + pixel + `","next":"answer"}}}`
	for name, images := range map[string]bool{"image turn": true, "text turn": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var turn ports.Turn
			hook := &duringHook{}
			exec := imageCLI{cli: &cli{l: &link{}, digest: "d1"}, mu: &sync.Mutex{}, turn: &turn, during: hook}
			w, l, caller, factory := imageWorkerWith(t, exec, true, images, &keptJournal{memoryJournal: journal(t)})
			hook.fn = func(ctx context.Context) {
				if _, err := factory.callback(ctx, ports.WorkParticipantCall{RequestID: "p1", Operation: "work_prepare", Args: json.RawMessage(args)}); err != nil {
					t.Error(err)
				}
			}
			w.Handle(t.Context(), workEnvelope(workskillv1.SkillNamesV2()))
			caller.mu.Lock()
			got := slices.Clone(caller.args)
			caller.mu.Unlock()
			if len(got) != 1 {
				t.Fatalf("calls that reached the work core: %v; host calls %v", got, kinds(l))
			}
			var decoded struct {
				Action struct {
					Handoff struct{ Done, Next string } `json:"handoff"`
				} `json:"action"`
			}
			if err := json.Unmarshal([]byte(got[0]), &decoded); err != nil {
				t.Fatal(err)
			}
			carries := strings.Contains(decoded.Action.Handoff.Done, pixel[:24])
			if carries == images || decoded.Action.Handoff.Next != "answer" || !strings.HasPrefix(decoded.Action.Handoff.Done, "read; ") {
				t.Fatalf("%s: the work core got %s", name, got[0])
			}
		})
	}
}

// tailedError is a CLI failure with the end of its stderr, as processhost.ExitError is.
type tailedError struct{ message, tail string }

func (e tailedError) Error() string      { return e.message }
func (e tailedError) StderrTail() string { return e.tail }

// lockedBuffer is a log sink the test reads while the worker writes it.
type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// E3: what the operator log keeps of a failed CLI turn never holds image data, wherever the CLI put it: its own report, the wrapped error or the end of stderr.
func TestFailedTurnLogKeepsNoImageData(t *testing.T) {
	t.Parallel()
	shot := screenshot()
	for name, failure := range map[string]error{
		"error text":                    errors.New("codex turn_failed boom data:image/png;base64," + shot + " end"),
		"bare base64":                   errors.New("codex turn_failed " + shot),
		"end of the stderr":             tailedError{message: "process exited with code 1", tail: "panic near " + shot[:600]},
		"percent-encoded one-pixel url": errors.New("codex turn_failed data:image/png;base64,%69VBORw0KGgoAAAANSUhEUgAAAAEAAAABCAAAAAA6fptVAAAAD0lEQVR4nAACAP3/AgADAAAGAAMh/KwGAAAAAElFTkSuQmCC end"),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			l := &link{}
			sink := &lockedBuffer{}
			w := hostworker.New(l, hostworker.Config{
				HostID: "h", StateRoot: t.TempDir(), Journal: journal(t), Executors: map[string]ports.CLIExecutor{"codex": &cli{l: l, digest: "d1", err: failure}},
				Principals: []ports.PrincipalInfo{{ID: "h-codex", Provider: "codex", AuthMode: "cli_login", Executors: []string{"codex"}}}, Credentials: credentials{},
				Now: func() time.Time { return time.Unix(0, generation) },
			}, slog.New(slog.NewTextHandler(sink, nil)))
			w.Probe(t.Context())
			if err := w.Register(t.Context()); err != nil {
				t.Fatal(err)
			}
			w.Handle(t.Context(), envelope())
			logged := sink.String()
			if !strings.Contains(logged, "turn failed") {
				t.Fatalf("the failure is not logged: %s", logged)
			}
			if strings.Contains(logged, shot[:80]) || strings.Contains(logged, "data:image") || strings.Contains(logged, "VBORw0KGgoAAAANSUhEUg") {
				t.Fatalf("the log holds image data: %.300s", logged)
			}
		})
	}
}
