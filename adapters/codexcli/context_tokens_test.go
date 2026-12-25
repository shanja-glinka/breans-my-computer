package codexcli

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	orch "github.com/shanja-glinka/agent-threads/services/main/internal/domain/orchestration"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
)

// codexStdout is what `codex exec --json` 0.169.0 printed for a turn of two calls to the model against a local server (a call of a tool, then the
// answer): turn.completed carries the sum of both calls (1000+1300 input, 50+30 output).
const codexStdout = `{"type":"thread.started","thread_id":"01a1e75f-1b93-7621-be32-51b1b3838305"}
{"type":"turn.started"}
{"type":"item.completed","item":{"id":"item_1","type":"agent_message","text":"done"}}
{"type":"turn.completed","usage":{"input_tokens":2300,"cached_input_tokens":1200,"cache_write_input_tokens":0,"output_tokens":80,"reasoning_output_tokens":0}}`

// codexRollout is the end of the rollout the same run wrote, its usage lines as they were: a token_usage_record and a token_count per call.
var codexRollout = strings.Join([]string{
	`{"timestamp":"2026-11-17T02:38:59.701Z","ordinal":14,"type":"token_usage_record","payload":{"thread_id":"01a1e75f-1b93-7621-be32-51b1b3838305","turn_id":"01a1e75f-1ba2-79c2-adac-4e537c57cb8d","session_id":"01a1e75f-1b93-7621-be32-51b1b3838305","root_turn_id":"01a1e75f-1ba2-79c2-adac-4e537c57cb8d","response_id":"resp_1","usage":{"input_tokens":1000,"cached_input_tokens":200,"cache_write_input_tokens":0,"output_tokens":50,"reasoning_output_tokens":0,"total_tokens":1050},"turn_token_usage":{"input_tokens":1000,"cached_input_tokens":200,"cache_write_input_tokens":0,"output_tokens":50,"reasoning_output_tokens":0,"total_tokens":1050},"thread_token_usage":{"input_tokens":1000,"cached_input_tokens":200,"cache_write_input_tokens":0,"output_tokens":50,"reasoning_output_tokens":0,"total_tokens":1050}}}`,
	`{"timestamp":"2026-11-17T02:38:59.702Z","ordinal":16,"type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":1000,"cached_input_tokens":200,"cache_write_input_tokens":0,"output_tokens":50,"reasoning_output_tokens":0,"total_tokens":1050},"last_token_usage":{"input_tokens":1000,"cached_input_tokens":200,"cache_write_input_tokens":0,"output_tokens":50,"reasoning_output_tokens":0,"total_tokens":1050},"last_usage_includes_reasoning":true,"model_context_window":258400},"rate_limits":{"limit_id":"codex","limit_name":null,"primary":null,"secondary":null,"credits":null,"individual_limit":null,"spend_control_reached":null,"plan_type":null,"rate_limit_reached_type":null}}}`,
	`{"timestamp":"2026-11-17T02:38:59.707Z","ordinal":19,"type":"token_usage_record","payload":{"thread_id":"01a1e75f-1b93-7621-be32-51b1b3838305","turn_id":"01a1e75f-1ba2-79c2-adac-4e537c57cb8d","session_id":"01a1e75f-1b93-7621-be32-51b1b3838305","root_turn_id":"01a1e75f-1ba2-79c2-adac-4e537c57cb8d","response_id":"resp_2","usage":{"input_tokens":1300,"cached_input_tokens":1000,"cache_write_input_tokens":0,"output_tokens":30,"reasoning_output_tokens":0,"total_tokens":1330},"turn_token_usage":{"input_tokens":2300,"cached_input_tokens":1200,"cache_write_input_tokens":0,"output_tokens":80,"reasoning_output_tokens":0,"total_tokens":2380},"thread_token_usage":{"input_tokens":2300,"cached_input_tokens":1200,"cache_write_input_tokens":0,"output_tokens":80,"reasoning_output_tokens":0,"total_tokens":2380}}}`,
	`{"timestamp":"2026-11-17T02:38:59.707Z","ordinal":20,"type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":2300,"cached_input_tokens":1200,"cache_write_input_tokens":0,"output_tokens":80,"reasoning_output_tokens":0,"total_tokens":2380},"last_token_usage":{"input_tokens":1300,"cached_input_tokens":1000,"cache_write_input_tokens":0,"output_tokens":30,"reasoning_output_tokens":0,"total_tokens":1330},"last_usage_includes_reasoning":true,"model_context_window":258400},"rate_limits":{"limit_id":"codex","limit_name":null,"primary":null,"secondary":null,"credits":null,"individual_limit":null,"spend_control_reached":null,"plan_type":null,"rate_limit_reached_type":null}}}`,
}, "\n") + "\n"

// codexResumed is what the same rollout holds after `codex exec resume` of the thread made another turn of two calls: the resume appends to it,
// and its turn.completed reported {"input_tokens":4600,"cached_input_tokens":2400,"output_tokens":160}, the sum of the thread, not of the turn.
var codexResumed = codexRollout + strings.Join([]string{
	`{"timestamp":"2026-11-17T02:43:23.537Z","ordinal":28,"type":"token_usage_record","payload":{"thread_id":"01a1e75f-1b93-7621-be32-51b1b3838305","turn_id":"01a1e763-2315-76e3-bb05-696265dfeb62","session_id":"01a1e75f-1b93-7621-be32-51b1b3838305","root_turn_id":"01a1e763-2315-76e3-bb05-696265dfeb62","response_id":"resp_3","usage":{"input_tokens":1000,"cached_input_tokens":200,"cache_write_input_tokens":0,"output_tokens":50,"reasoning_output_tokens":0,"total_tokens":1050},"turn_token_usage":{"input_tokens":1000,"cached_input_tokens":200,"cache_write_input_tokens":0,"output_tokens":50,"reasoning_output_tokens":0,"total_tokens":1050},"thread_token_usage":{"input_tokens":3300,"cached_input_tokens":1400,"cache_write_input_tokens":0,"output_tokens":130,"reasoning_output_tokens":0,"total_tokens":3430}}}`,
	`{"timestamp":"2026-11-17T02:43:23.538Z","ordinal":30,"type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":3300,"cached_input_tokens":1400,"cache_write_input_tokens":0,"output_tokens":130,"reasoning_output_tokens":0,"total_tokens":3430},"last_token_usage":{"input_tokens":1000,"cached_input_tokens":200,"cache_write_input_tokens":0,"output_tokens":50,"reasoning_output_tokens":0,"total_tokens":1050},"last_usage_includes_reasoning":true,"model_context_window":258400},"rate_limits":{"limit_id":"codex","limit_name":null,"primary":null,"secondary":null,"credits":null,"individual_limit":null,"spend_control_reached":null,"plan_type":null,"rate_limit_reached_type":null}}}`,
	`{"timestamp":"2026-11-17T02:43:23.543Z","ordinal":33,"type":"token_usage_record","payload":{"thread_id":"01a1e75f-1b93-7621-be32-51b1b3838305","turn_id":"01a1e763-2315-76e3-bb05-696265dfeb62","session_id":"01a1e75f-1b93-7621-be32-51b1b3838305","root_turn_id":"01a1e763-2315-76e3-bb05-696265dfeb62","response_id":"resp_4","usage":{"input_tokens":1300,"cached_input_tokens":1000,"cache_write_input_tokens":0,"output_tokens":30,"reasoning_output_tokens":0,"total_tokens":1330},"turn_token_usage":{"input_tokens":2300,"cached_input_tokens":1200,"cache_write_input_tokens":0,"output_tokens":80,"reasoning_output_tokens":0,"total_tokens":2380},"thread_token_usage":{"input_tokens":4600,"cached_input_tokens":2400,"cache_write_input_tokens":0,"output_tokens":160,"reasoning_output_tokens":0,"total_tokens":4760}}}`,
	`{"timestamp":"2026-11-17T02:43:23.544Z","ordinal":34,"type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":4600,"cached_input_tokens":2400,"cache_write_input_tokens":0,"output_tokens":160,"reasoning_output_tokens":0,"total_tokens":4760},"last_token_usage":{"input_tokens":1300,"cached_input_tokens":1000,"cache_write_input_tokens":0,"output_tokens":30,"reasoning_output_tokens":0,"total_tokens":1330},"last_usage_includes_reasoning":true,"model_context_window":258400},"rate_limits":{"limit_id":"codex","limit_name":null,"primary":null,"secondary":null,"credits":null,"individual_limit":null,"spend_control_reached":null,"plan_type":null,"rate_limit_reached_type":null}}}`,
}, "\n") + "\n"

const codexThread = "01a1e75f-1b93-7621-be32-51b1b3838305"

// writeRollout writes content as the rollout of codexThread in the sessions of the CLI home and returns its path.
func writeRollout(t *testing.T, home, content string) string {
	t.Helper()
	dir := filepath.Join(home, "sessions", "2026", "11", "17")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "rollout-2026-11-17T03-38-52-"+codexThread+".jsonl")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// TestTheSumOfACodexTurnIsNoContext (IMPL-072 A2, live check of 17 November): the usage on stdout is the sum over the calls of the turn, so Parse
// reports no context from it; the billing figures stay the sum.
func TestTheSumOfACodexTurnIsNoContext(t *testing.T) {
	res, err := Parse([]byte(codexStdout), nil)
	if err != nil {
		t.Fatal(err)
	}
	if res.Usage == nil || res.Usage.ContextTokens != 0 || res.Usage.ContextOutputTokens != 0 || res.Usage.InputTokens != 2300 || res.Usage.OutputTokens != 80 {
		t.Fatalf("usage = %+v", res.Usage)
	}
}

// turnOf returns the usage turn.completed reported as orch.Usage of a turn.
func turnOf(input, cached, output int64) *orch.Usage {
	return &orch.Usage{Scope: orch.UsageTurnDelta, InputTokens: input, CachedTokens: cached, OutputTokens: output, Complete: true}
}

// TestTheContextOfACodexTurnIsItsLastCall: the rollout gives the input (cached part included) and the output of the last call, 1300 and 30, not the
// sums 2300 and 80; a record of another turn, a missing rollout or a thread id that is no id give no measurement.
func TestTheContextOfACodexTurnIsItsLastCall(t *testing.T) {
	root := t.TempDir()
	path := writeRollout(t, root, codexRollout)
	u := turnOf(2300, 1200, 80)
	turnUsage(u, startMark, root, codexThread)
	if *u != (orch.Usage{Scope: orch.UsageTurnDelta, InputTokens: 2300, CachedTokens: 1200, OutputTokens: 80, Complete: true, ContextTokens: 1300, ContextOutputTokens: 30}) {
		t.Fatalf("usage of the start = %+v; want the turn 2300/1200/80 and the last call 1300/30", u)
	}
	// The end of a long rollout is enough: a first line cut by the tail is skipped.
	if err := os.WriteFile(path, []byte(`{"type":"response_item","payload":{"text":"`+strings.Repeat("x", rolloutTail)+`"}}`+"\n"+codexRollout), 0o600); err != nil {
		t.Fatal(err)
	}
	if call, _, ok := lastCall(root, codexThread, startMark, turnOf(2300, 1200, 80)); !ok || call.InputTokens != 1300 || call.OutputTokens != 30 {
		t.Fatalf("last call of a long rollout = %+v, %t", call, ok)
	}
	// The turn just parsed wrote no record (its sums differ from the last one): an earlier turn is never taken.
	if _, _, ok := lastCall(root, codexThread, startMark, turnOf(900, 0, 10)); ok {
		t.Fatal("a record of another turn was taken")
	}
	// Only the first call written so far: neither of its sums is the turn's.
	first := strings.SplitN(codexRollout, "\n", 3)
	writeRollout(t, root, first[0]+"\n"+first[1]+"\n")
	if _, _, ok := lastCall(root, codexThread, startMark, turnOf(2300, 1200, 80)); ok {
		t.Fatal("the record of the first call was taken for the turn")
	}
	for _, c := range []struct{ root, id string }{{"", codexThread}, {t.TempDir(), codexThread}, {root, "*"}, {root, "../x"}} {
		if _, _, ok := lastCall(c.root, c.id, startMark, turnOf(2300, 1200, 80)); ok {
			t.Errorf("root %q id %q gave a measurement", c.root, c.id)
		}
	}
}

// startMark is the mark of a start: no rollout before the turn.
var startMark = rolloutMark{known: true}

// resume writes before as the rollout in home, takes the mark of a resume of its thread as the executor does before the CLI runs, appends what the
// turn writes and returns the mark.
func resume(t *testing.T, home, before, written string) rolloutMark {
	t.Helper()
	path := writeRollout(t, home, before)
	mark := markRollout(ports.Turn{Mode: ports.TurnResume, NativeHandle: codexThread}, home)
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	if _, err := f.WriteString(written); err != nil {
		t.Fatal(err)
	}
	return mark
}

// resumedTurn is what the resumed turn appended to the rollout.
var resumedTurn = strings.TrimPrefix(codexResumed, codexRollout)

// TestAResumedCodexTurnIsChargedForItselfOnly (live check of 17 November): turn.completed of `exec resume` is the sum of the whole thread
// (4600/2400/160 after two turns of 2300/1200/80); the usage of the turn becomes its own sum from the rollout, and without a record of this run it is
// marked cumulative, which the Orchestrator does not settle, instead of being charged again. A start without a rollout keeps its figures.
func TestAResumedCodexTurnIsChargedForItselfOnly(t *testing.T) {
	u := turnOf(4600, 2400, 160)
	turnUsage(u, resume(t, t.TempDir(), codexRollout, resumedTurn), "", codexThread)
	if u.Scope != orch.UsageCumulativeSession {
		t.Fatalf("usage without a home = %+v", u)
	}
	home := t.TempDir()
	u = turnOf(4600, 2400, 160)
	turnUsage(u, resume(t, home, codexRollout, resumedTurn), home, codexThread)
	if *u != (orch.Usage{Scope: orch.UsageTurnDelta, InputTokens: 2300, CachedTokens: 1200, OutputTokens: 80, Complete: true, ContextTokens: 1300, ContextOutputTokens: 30}) {
		t.Fatalf("usage of the resumed turn = %+v; want the turn 2300/1200/80 and the last call 1300/30", u)
	}
	cumulative := orch.Usage{Scope: orch.UsageCumulativeSession, InputTokens: 4600, CachedTokens: 2400, OutputTokens: 160, Complete: true}
	// No rollout before the turn: nothing can be shown to be the turn's.
	empty := t.TempDir()
	mark := markRollout(ports.Turn{Mode: ports.TurnResume, NativeHandle: codexThread}, empty)
	writeRollout(t, empty, codexResumed)
	u = turnOf(4600, 2400, 160)
	turnUsage(u, mark, empty, codexThread)
	if *u != cumulative {
		t.Fatalf("usage of a resumed turn without a rollout before it = %+v; want the cumulative figures, no context", u)
	}
	// The rollout already held the record and the run wrote none: the record is not this run's.
	home = t.TempDir()
	u = turnOf(4600, 2400, 160)
	turnUsage(u, resume(t, home, codexResumed, ""), home, codexThread)
	if *u != cumulative {
		t.Fatalf("usage of a resumed turn that wrote no record = %+v; want the cumulative figures, no context", u)
	}
	u = turnOf(2300, 1200, 80)
	turnUsage(u, startMark, t.TempDir(), codexThread)
	if *u != *turnOf(2300, 1200, 80) {
		t.Fatalf("usage of a start without its rollout = %+v", u)
	}
}

// TestARecordIsBoundToItsTurn (reviews of 17 November): the stream names no turn, so the record must be the last of the rollout, of this thread,
// after the mark taken before the run in the same file, with the sum of the thread that turn.completed reported (and, for a start, the same sum of
// the turn). A record that the next turn appended after this one, whose sum of the turn happens to equal what this start reported, is refused, and
// no earlier record is taken instead; so are a file cut short or replaced after the mark.
func TestARecordIsBoundToItsTurn(t *testing.T) {
	home := t.TempDir()
	writeRollout(t, home, codexResumed)
	if _, _, ok := lastCall(home, codexThread, startMark, turnOf(2300, 1200, 80)); ok {
		t.Fatal("the record of the next turn (turn 2300/1200/80, thread 4600/2400/160) was taken for the start that reported 2300/1200/80")
	}
	home = t.TempDir()
	if call, sum, ok := lastCall(home, codexThread, resume(t, home, codexRollout, resumedTurn), turnOf(4600, 2400, 160)); !ok || call.InputTokens != 1300 || sum.InputTokens != 2300 {
		t.Fatalf("the resumed turn itself = %+v %+v %t", call, sum, ok)
	}
	home = t.TempDir()
	other := strings.ReplaceAll(resumedTurn, `"thread_id":"`+codexThread+`"`, `"thread_id":"another-thread"`)
	if _, _, ok := lastCall(home, codexThread, resume(t, home, codexRollout, other), turnOf(4600, 2400, 160)); ok {
		t.Fatal("a record of another thread was taken")
	}
	// Cut short after the mark: the old part and the turn's record no longer stand where the mark says.
	home = t.TempDir()
	mark := resume(t, home, codexResumed+codexRollout, "")
	writeRollout(t, home, codexResumed)
	if _, _, ok := lastCall(home, codexThread, mark, turnOf(4600, 2400, 160)); ok {
		t.Fatal("a rollout cut short after the mark was read")
	}
	// Replaced after the mark: another file under the same name.
	home = t.TempDir()
	mark = resume(t, home, codexRollout, "")
	path := writeRollout(t, home, "")
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	writeRollout(t, home, codexRollout+strings.Repeat("\n", 4)+resumedTurn)
	if _, _, ok := lastCall(home, codexThread, mark, turnOf(4600, 2400, 160)); ok {
		t.Fatal("a rollout replaced after the mark was read")
	}
}

// TestAnEntrySwappedBeforeItIsOpenedIsRefused (review of 17 November): a folder or the rollout replaced between its Lstat and its opening is not the
// file the walk checked (os.SameFile), and gives no measurement.
func TestAnEntrySwappedBeforeItIsOpenedIsRefused(t *testing.T) {
	for _, entry := range []string{"2026", "11", "17", "rollout"} {
		home := t.TempDir()
		path := writeRollout(t, home, codexRollout)
		if _, _, ok := lastCall(home, codexThread, startMark, turnOf(2300, 1200, 80)); !ok {
			t.Fatal("control: the rollout is read")
		}
		swapped := false
		walk := rolloutWalk{beforeOpen: func(_ *os.Root, name string) {
			match := name == entry || entry == "rollout" && name == filepath.Base(path)
			if swapped || !match {
				return
			}
			swapped = true
			// The entry is moved away and an entry of the same name with the same rollout takes its place.
			target := filepath.Join(home, "sessions", "2026", "11", "17")
			switch entry {
			case "2026":
				target = filepath.Join(home, "sessions", "2026")
			case "11":
				target = filepath.Join(home, "sessions", "2026", "11")
			case "rollout":
				target = path
			}
			if err := os.Rename(target, target+".old"); err != nil {
				t.Error(err)
				return
			}
			writeRollout(t, home, codexRollout)
		}}
		if _, _, ok := walk.lastCall(home, codexThread, startMark, turnOf(2300, 1200, 80)); ok || !swapped {
			t.Errorf("%s swapped (%t) before it was opened: a measurement was read", entry, swapped)
		}
	}
}

// TestTheRolloutIsReadInsideTheHomeOnly (review of 17 November): a link in place of the sessions folder, of a folder of a date or of the rollout,
// and a FIFO named as the rollout give no measurement, and the FIFO does not hold the read.
func TestTheRolloutIsReadInsideTheHomeOnly(t *testing.T) {
	elsewhere := t.TempDir()
	path := writeRollout(t, elsewhere, codexRollout)
	reported := turnOf(2300, 1200, 80)
	if _, _, ok := lastCall(elsewhere, codexThread, startMark, reported); !ok {
		t.Fatal("control: the rollout outside is readable where it is")
	}
	links := map[string]func(home string) error{
		"sessions": func(home string) error {
			return os.Symlink(filepath.Join(elsewhere, "sessions"), filepath.Join(home, "sessions"))
		},
		"year": func(home string) error {
			if err := os.MkdirAll(filepath.Join(home, "sessions"), 0o700); err != nil {
				return err
			}
			return os.Symlink(filepath.Join(elsewhere, "sessions", "2026"), filepath.Join(home, "sessions", "2026"))
		},
		"day": func(home string) error {
			if err := os.MkdirAll(filepath.Join(home, "sessions", "2026", "11"), 0o700); err != nil {
				return err
			}
			return os.Symlink(filepath.Dir(path), filepath.Join(home, "sessions", "2026", "11", "17"))
		},
		"file": func(home string) error {
			if err := os.MkdirAll(filepath.Join(home, "sessions", "2026", "11", "17"), 0o700); err != nil {
				return err
			}
			return os.Symlink(path, filepath.Join(home, "sessions", "2026", "11", "17", filepath.Base(path)))
		},
		"fifo": func(home string) error {
			if err := os.MkdirAll(filepath.Join(home, "sessions", "2026", "11", "17"), 0o700); err != nil {
				return err
			}
			return unix.Mkfifo(filepath.Join(home, "sessions", "2026", "11", "17", filepath.Base(path)), 0o600)
		},
	}
	for name, prepare := range links {
		home := t.TempDir()
		if err := prepare(home); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		done := make(chan bool, 1)
		go func() { _, _, ok := lastCall(home, codexThread, startMark, reported); done <- ok }()
		select {
		case ok := <-done:
			if ok {
				t.Errorf("%s: a measurement was read through it", name)
			}
		case <-time.After(10 * time.Second):
			t.Fatalf("%s: the read hangs", name)
		}
	}
}

// TestTheRolloutsOfATurnAreFoundWhereItsCLIWritesThem: the journal of a login-bound turn, else CODEX_HOME, else the default under HOME.
func TestTheRolloutsOfATurnAreFoundWhereItsCLIWritesThem(t *testing.T) {
	for _, c := range []struct {
		turn ports.Turn
		env  []string
		want string
	}{
		{ports.Turn{LoginBind: "codex", Journal: "/j"}, []string{"CODEX_HOME=/cli"}, "/j"},
		{ports.Turn{}, []string{"HOME=/h", "CODEX_HOME=/old", "CODEX_HOME=/c"}, "/c"},
		{ports.Turn{}, []string{"HOME=/h"}, "/h/.codex"},
		{ports.Turn{}, []string{"CODEX_HOME=relative", "HOME=/h"}, ""},
		{ports.Turn{}, nil, ""},
	} {
		if got := cliHome(c.turn, c.env); got != c.want {
			t.Errorf("cliHome(%+v, %v) = %q, want %q", c.turn, c.env, got, c.want)
		}
	}
}

// rolloutRunner is a CLI that writes the rollout into the CODEX_HOME it is given and prints the stdout of the run.
type rolloutRunner struct {
	t       *testing.T
	rollout string
}

func (rolloutRunner) Resolve(string) (ports.Binary, error) { return ports.Binary{Path: "codex"}, nil }

func (r rolloutRunner) Run(_ context.Context, p ports.Process) ([]byte, error) {
	for _, kv := range p.Env {
		if home, ok := strings.CutPrefix(kv, "CODEX_HOME="); ok && r.rollout != "" {
			writeRollout(r.t, home, r.rollout)
		}
	}
	return []byte(codexStdout), nil
}

// TestACodexRunReportsTheContextOfItsLastCall: the executor reads the rollout of its CLI after the run; without it the run reports no context and
// keeps the sums of the turn.
func TestACodexRunReportsTheContextOfItsLastCall(t *testing.T) {
	for _, c := range []struct {
		rollout          string
		context, outputs int64
	}{{codexRollout, 1300, 30}, {"", 0, 0}} {
		home := t.TempDir()
		res, err := New(Config{Bin: "codex", Runner: rolloutRunner{t, c.rollout}, CodexHome: filepath.Join(home, "codex")}).Run(t.Context(), ports.Turn{Home: home, Workdir: home, UserPrompt: "hi"}, nil)
		if err != nil {
			t.Fatal(err)
		}
		if u := res.Usage; u == nil || u.ContextTokens != c.context || u.ContextOutputTokens != c.outputs || u.InputTokens != 2300 || u.OutputTokens != 80 {
			t.Fatalf("rollout %t: usage = %+v", c.rollout != "", res.Usage)
		}
	}
}
