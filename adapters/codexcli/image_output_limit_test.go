package codexcli_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/adapters/processhost"
	"github.com/shanja-glinka/agent-threads/services/main/internal/platform/machinehttp"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	orchv1 "github.com/shanja-glinka/agent-threads/services/main/internal/wire/orchv1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/codexcli"
)

// imageMarker stands for the base64 of a PNG: letters only, so it is valid base64 text, and unmistakable in any output.
const imageMarker = "IMGPNGDATA"

// streamRunner plays a CLI that wrote stream to stdout, through the real bounded process host with the limits the executor asks for.
type streamRunner struct {
	stream, stderr string
	limit, image   int
}

func (*streamRunner) Resolve(string) (ports.Binary, error) {
	return ports.Binary{Path: "/cli/codex"}, nil
}

func (r *streamRunner) Run(ctx context.Context, p ports.Process) ([]byte, error) {
	r.limit, r.image = p.MaxOutput, p.ImageAllowance
	file := filepath.Join(os.TempDir(), fmt.Sprintf("%s-stream-%d.jsonl", "codex", time.Now().UnixNano()))
	if err := os.WriteFile(file, []byte(r.stream), 0o600); err != nil {
		return nil, err
	}
	defer os.Remove(file) //nolint:errcheck // synthetic stream in the temporary folder
	command := []string{"cat", file}
	if r.stderr != "" {
		errFile := file + ".err"
		if err := os.WriteFile(errFile, []byte(r.stderr), 0o600); err != nil {
			return nil, err
		}
		defer os.Remove(errFile) //nolint:errcheck // synthetic stream in the temporary folder
		command = []string{"sh", "-c", "cat \"$0\"; cat \"$1\" >&2; exit 1", file, errFile}
	}
	return processhost.Run(ctx, processhost.Config{Command: command, Grace: time.Second, MaxOutput: p.MaxOutput, MaxRSSKB: 4 << 20, ImageAllowance: p.ImageAllowance, ImageBytes: p.ImageBytes}, nil)
}

func imageTurn(t *testing.T, image bool) ports.Turn {
	t.Helper()
	turn := ports.Turn{UserPrompt: "digest", Workdir: t.TempDir(), Home: t.TempDir(), MaxOutputBytes: 1 << 20, Model: "m"}
	if image {
		turn.ProfileRequired = true
		turn.PersonalRoleMCPAddress, turn.PersonalRoleMCPToken = "http://127.0.0.1:1/mcp", "token"
		turn.PersonalRoleTools = []orchv1.PersonalRoleTool{{Name: "desktop_image", ImageOutputVersion: orchv1.PersonalRoleImageOutputVersionPNGBase64V1}}
	}
	return turn
}

// pngHead is the base64 of the first 12 bytes of a PNG: an image payload must start as an image does to take the image allowance.
const pngHead = "iVBORw0KGgoAAAAN"

// imagePayload is size bytes of base64 that starts as a PNG and goes on with the marker, cut to whole base64 quads.
func imagePayload(size int) string {
	p := pngHead + strings.Repeat(imageMarker, max(size-len(pngHead), 0)/len(imageMarker))
	return p[:len(p)/4*4]
}

// result is what the host sends as the receipt of a turn.
func receiptSize(t *testing.T, result ports.TurnResult) int {
	t.Helper()
	raw, err := json.Marshal(result)
	if err != nil {
		t.Fatal(err)
	}
	return len(raw)
}

// noImage fails when the marker of an image is in v, which stands for something the host keeps.
func noImage(t *testing.T, what string, v any) {
	t.Helper()
	if raw, _ := json.Marshal(v); strings.Contains(string(raw), imageMarker) {
		t.Fatalf("%s carries image data (D-156 point 6): %.200s", what, raw)
	}
}

// item is one mcp_tool_call line of codex exec --json; its result holds the image content once, in item.completed.
func item(kind string, i, size int) string {
	body := map[string]any{"id": fmt.Sprint("item_", i), "type": "mcp_tool_call", "server": "breans_personal_role", "tool": "desktop_image", "status": "in_progress", "result": nil}
	if kind == "item.completed" {
		body["status"] = "completed"
		body["result"] = map[string]any{"content": []any{
			map[string]any{"type": "text", "text": `{"allowed":true}`},
			map[string]any{"type": "image", "data": imagePayload(size), "mimeType": "image/png"},
		}}
	}
	raw, _ := json.Marshal(map[string]any{"type": kind, "item": body})
	return string(raw) + "\n"
}

// bigTextItem is a tool result with a small image and size bytes of text beside it.
func bigTextItem(size int) string {
	raw, _ := json.Marshal(map[string]any{"type": "item.completed", "item": map[string]any{"id": "big", "type": "mcp_tool_call", "status": "completed", "result": map[string]any{"content": []any{
		map[string]any{"type": "text", "text": strings.Repeat("t", size)},
		map[string]any{"type": "image", "data": imagePayload(1 << 10), "mimeType": "image/png"},
	}}}})
	return string(raw) + "\n"
}

func answer(text string) string {
	raw, _ := json.Marshal(map[string]any{"type": "item.completed", "item": map[string]any{"id": "m", "type": "agent_message", "text": text}})
	return string(raw) + "\n"
}

const (
	header = `{"type":"thread.started","thread_id":"t1"}` + "\n" + `{"type":"turn.started"}` + "\n"
	footer = `{"type":"turn.completed","usage":{"input_tokens":1,"cached_input_tokens":0,"output_tokens":1}}` + "\n"
)

// stream is what codex exec --json writes for a turn with n desktop_image calls and the answer after them.
func stream(n, size int, text string) string {
	var b strings.Builder
	b.WriteString(header)
	for i := range n {
		b.WriteString(item("item.started", i, 0) + item("item.completed", i, size))
	}
	b.WriteString(answer(text) + footer)
	return b.String()
}

func run(t *testing.T, runner *streamRunner, turn ports.Turn) (ports.TurnResult, error) {
	t.Helper()
	return codexcli.New(codexcli.Config{Bin: "codex", Runner: runner}).Run(t.Context(), turn, nil)
}

// Live 17 November: four desktop_image results (about 6 MiB of base64 within the 8 MiB image budget) killed the turn with "process exceeded output
// byte limit". The images are charged to their own allowance now, and the text and stderr limits stay what they were.
func TestCodexTurnWithImageToolsSurvivesTheEchoOfItsImages(t *testing.T) {
	t.Parallel()
	const n, size = 4, 1500 << 10
	if total := n * size; total >= ports.ToolImageBudgetBytes || total <= ports.MinTurnOutputBytes {
		t.Fatalf("the fixture must sit between the old limit and the image budget, got %d", total)
	}
	runner := &streamRunner{stream: stream(n, size, `{"digest":"ok"}`)}
	events := make(chan ports.TurnEvent, 64)
	result, err := codexcli.New(codexcli.Config{Bin: "codex", Runner: runner}).Run(t.Context(), imageTurn(t, true), events)
	if err != nil {
		t.Fatalf("the turn failed: %v", err)
	}
	if runner.limit != ports.MinTurnOutputBytes || runner.image != ports.ToolImageEchoFactor*ports.ToolImageBudgetBytes {
		t.Fatalf("limits = text %d, images %d; want the old text limit and the image allowance", runner.limit, runner.image)
	}
	if result.RawText != `{"digest":"ok"}` {
		t.Fatalf("answer = %q", result.RawText)
	}
	close(events)
	for e := range events {
		noImage(t, "a turn event", e)
	}
	noImage(t, "the turn result", result)
	if size := receiptSize(t, result); size > machinehttp.MaxBody/2 {
		t.Fatalf("the receipt is %d bytes, too close to the %d bytes the Orchestrator takes", size, machinehttp.MaxBody)
	}
}

// A turn without an image tool keeps the old limit: the same stream still fails there.
func TestCodexTurnWithoutImageToolsKeepsTheOldLimit(t *testing.T) {
	t.Parallel()
	runner := &streamRunner{stream: stream(4, 1500<<10, "ok")}
	_, err := run(t, runner, imageTurn(t, false))
	if err == nil || !strings.Contains(err.Error(), "output byte limit") {
		t.Fatalf("err = %v, want the output byte limit", err)
	}
	if runner.limit != ports.MinTurnOutputBytes || runner.image != 0 {
		t.Fatalf("limits = %d, %d; want the old %d and no image allowance", runner.limit, runner.image, ports.MinTurnOutputBytes)
	}
}

// E2: the allowance is for images only. On an image turn a 5 MiB answer still fails the old way, so no receipt the Orchestrator cannot take is ever made,
// and stderr keeps its limit too; images beyond the allowance fail as well.
func TestCodexImageAllowanceIsForImagesOnly(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		runner *streamRunner
		want   string
	}{
		"a 5 MiB answer":               {&streamRunner{stream: stream(1, 1<<20, strings.Repeat("a", 5<<20))}, "output byte limit"},
		"a 5 MiB text beside an image": {&streamRunner{stream: stream(0, 0, "x") + bigTextItem(5<<20)}, "output byte limit"},
		"images beyond the allowance":  {&streamRunner{stream: stream(5, 4<<20, "ok")}, "output byte limit"},
		"stderr beyond its limit":      {&streamRunner{stream: stream(1, 1<<20, "ok"), stderr: strings.Repeat("e", 5<<20)}, "output byte limit"},
	} {
		_, err := run(t, tc.runner, imageTurn(t, true))
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: err = %v, want %q", name, err, tc.want)
		}
	}
}

// E3: what a failed turn reports in its error, which reaches the operator log, holds no image data wherever the CLI put it.
func TestCodexFailureReportKeepsImagesOutOfTheError(t *testing.T) {
	t.Parallel()
	cases := map[string]string{
		"turn.failed message": header + `{"type":"turn.failed","error":{"message":"boom data:image/png;base64,` + imagePayload(8<<10) + `"}}` + "\n",
		"error event":         header + `{"type":"error","message":"` + imagePayload(8<<10) + `"}` + "\n",
	}
	for name, stream := range cases {
		_, err := run(t, &streamRunner{stream: stream}, imageTurn(t, true))
		if err == nil || strings.Contains(err.Error(), imageMarker) || strings.Contains(err.Error(), "data:image") {
			t.Errorf("%s: err = %v, want a failure without image data", name, err)
		}
	}
}

// E4: every turn that admits screenshots writes no rollout, a task session included, and never resumes one; a text turn keeps its rollout.
func TestCodexImageTurnsKeepNoRollout(t *testing.T) {
	t.Parallel()
	personal := imageTurn(t, true)
	if !slices.Contains(codexcli.Args(personal, "", nil), "--ephemeral") {
		t.Fatal("a personal image turn runs with a rollout")
	}
	if slices.Contains(codexcli.Args(imageTurn(t, false), "", nil), "--ephemeral") {
		t.Fatal("a text turn lost its rollout")
	}
	task := imageTurn(t, true)
	task.TaskSession = true
	if !slices.Contains(codexcli.Args(task, "", nil), "--ephemeral") {
		t.Fatal("an image turn of a task session runs with a rollout")
	}
	textTask := imageTurn(t, false)
	textTask.TaskSession = true
	if slices.Contains(codexcli.Args(textTask, "", nil), "--ephemeral") {
		t.Fatal("a text turn of a task session lost the rollout it is resumed from")
	}
	resume := imageTurn(t, true)
	resume.Mode, resume.NativeHandle = ports.TurnResume, "t0"
	runner := &streamRunner{stream: stream(0, 0, "ok")}
	if _, err := run(t, runner, resume); !errors.Is(err, ports.ErrNotStarted) || runner.limit != 0 {
		t.Fatalf("an image turn that would resume: err = %v, spawned = %t; want it refused before the CLI", err, runner.limit != 0)
	}
}

// E2 (review of 17 November): only the base64 data of the image blocks of a tool result is charged to the images. A block that says image and has no
// data takes nothing off the text of its line, and neither do the escapes of that text: a 3 MiB text of quotes is 6 MiB in the line.
func TestCodexImageAllowanceChargesOnlyImageData(t *testing.T) {
	t.Parallel()
	quotes := strings.Repeat(`"`, 3<<20)
	line := func(image map[string]any) string {
		raw, _ := json.Marshal(map[string]any{"type": "item.completed", "item": map[string]any{"id": "q", "type": "mcp_tool_call", "status": "completed", "result": map[string]any{"content": []any{
			map[string]any{"type": "text", "text": quotes}, image,
		}}}})
		return string(raw) + "\n"
	}
	for name, s := range map[string]string{
		"an image block without data":  stream(0, 0, "x") + line(map[string]any{"type": "image", "mimeType": "image/png"}),
		"an image block with text":     stream(0, 0, "x") + line(map[string]any{"type": "image", "data": "not base64 at all", "mimeType": "image/png"}),
		"escaped text beside an image": stream(0, 0, "x") + line(map[string]any{"type": "image", "data": imagePayload(1 << 10), "mimeType": "image/png"}),
	} {
		if _, err := run(t, &streamRunner{stream: s}, imageTurn(t, true)); err == nil || !strings.Contains(err.Error(), "output byte limit") {
			t.Errorf("%s: err = %v, want the output byte limit", name, err)
		}
	}
	// E2 (round 3): data that is no image, and an image outside the completed item of the call, take no image allowance: 5 MiB of them fail.
	fake := func(kind, data string) string {
		raw, _ := json.Marshal(map[string]any{"type": kind, "item": map[string]any{"id": "f", "type": "mcp_tool_call", "status": "completed", "result": map[string]any{"content": []any{
			map[string]any{"type": "image", "data": data, "mimeType": "image/png"},
		}}}})
		return string(raw) + "\n"
	}
	for name, s := range map[string]string{
		"5 MiB of A":                stream(0, 0, "x") + fake("item.completed", strings.Repeat("A", 5<<20)),
		"5 MiB of padding":          stream(0, 0, "x") + fake("item.completed", strings.Repeat("=", 5<<20)),
		"an image in another event": stream(0, 0, "x") + fake("item.updated", imagePayload(5<<20)),
	} {
		if _, err := run(t, &streamRunner{stream: s}, imageTurn(t, true)); err == nil || !strings.Contains(err.Error(), "output byte limit") {
			t.Errorf("%s: err = %v, want the output byte limit", name, err)
		}
	}
}
