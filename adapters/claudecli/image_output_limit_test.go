package claudecli_test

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
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/claudecli"
)

// imageMarker stands for the base64 of a PNG: letters only, so it is valid base64 text, and unmistakable in any output.
const imageMarker = "IMGPNGDATA"

// streamRunner plays a CLI that wrote stream to stdout, through the real bounded process host with the limits the executor asks for.
type streamRunner struct {
	stream, stderr string
	limit, image   int
}

func (*streamRunner) Resolve(string) (ports.Binary, error) {
	return ports.Binary{Path: "/cli/claude"}, nil
}

func (r *streamRunner) Run(ctx context.Context, p ports.Process) ([]byte, error) {
	r.limit, r.image = p.MaxOutput, p.ImageAllowance
	file := filepath.Join(os.TempDir(), fmt.Sprintf("%s-stream-%d.jsonl", "claude", time.Now().UnixNano()))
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

// userLine is the tool_result line of stream-json: its content holds the image once.
func userLine(i, size int) string {
	raw, _ := json.Marshal(map[string]any{"type": "user", "session_id": "s1", "message": map[string]any{"role": "user", "content": []any{
		map[string]any{"type": "tool_result", "tool_use_id": fmt.Sprint("t", i), "content": []any{
			map[string]any{"type": "text", "text": `{"allowed":true}`},
			map[string]any{"type": "image", "source": map[string]any{"type": "base64", "media_type": "image/png", "data": imagePayload(size)}},
		}},
	}}})
	return string(raw) + "\n"
}

// bigTextLine is a tool result with a small image and size bytes of text beside it.
func bigTextLine(size int) string {
	raw, _ := json.Marshal(map[string]any{"type": "user", "message": map[string]any{"role": "user", "content": []any{
		map[string]any{"type": "tool_result", "tool_use_id": "big", "content": []any{
			map[string]any{"type": "text", "text": strings.Repeat("t", size)},
			map[string]any{"type": "image", "source": map[string]any{"type": "base64", "media_type": "image/png", "data": imagePayload(1 << 10)}},
		}},
	}}})
	return string(raw) + "\n"
}

const header = `{"type":"system","subtype":"init","session_id":"s1","model":"m"}` + "\n"

func resultLine(text string, failed bool) string {
	raw, _ := json.Marshal(map[string]any{"type": "result", "subtype": map[bool]string{false: "success", true: "error_during_execution"}[failed], "is_error": failed, "result": text, "session_id": "s1"})
	return string(raw) + "\n"
}

// stream is what claude -p --output-format stream-json writes for a turn with n desktop_image calls and the result after them.
func stream(n, size int, text string) string {
	var b strings.Builder
	b.WriteString(header)
	for i := range n {
		b.WriteString(userLine(i, size))
	}
	b.WriteString(resultLine(text, false))
	return b.String()
}

func run(t *testing.T, runner *streamRunner, turn ports.Turn) (ports.TurnResult, error) {
	t.Helper()
	return claudecli.New(claudecli.Config{Bin: "claude", Runner: runner}).Run(t.Context(), turn, nil)
}

// The same live failure as for Codex: four desktop_image results exceeded the 4 MiB text floor of the CLI process.
func TestClaudeTurnWithImageToolsSurvivesTheEchoOfItsImages(t *testing.T) {
	t.Parallel()
	const n, size = 4, 1500 << 10
	if total := n * size; total >= ports.ToolImageBudgetBytes || total <= ports.MinTurnOutputBytes {
		t.Fatalf("the fixture must sit between the old limit and the image budget, got %d", total)
	}
	runner := &streamRunner{stream: stream(n, size, `{"digest":"ok"}`)}
	events := make(chan ports.TurnEvent, 64)
	result, err := claudecli.New(claudecli.Config{Bin: "claude", Runner: runner}).Run(t.Context(), imageTurn(t, true), events)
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
func TestClaudeTurnWithoutImageToolsKeepsTheOldLimit(t *testing.T) {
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

// The allowance is for images only: on an image turn a 5 MiB result still fails the old way, text beside an image is text, stderr keeps its
// limit, and images beyond the allowance fail.
func TestClaudeImageAllowanceIsForImagesOnly(t *testing.T) {
	t.Parallel()
	for name, runner := range map[string]*streamRunner{
		"a 5 MiB result":               {stream: stream(1, 1<<20, strings.Repeat("a", 5<<20))},
		"a 5 MiB text beside an image": {stream: header + bigTextLine(5<<20) + resultLine("ok", false)},
		"images beyond the allowance":  {stream: stream(5, 4<<20, "ok")},
		"stderr beyond its limit":      {stream: stream(1, 1<<20, "ok"), stderr: strings.Repeat("e", 5<<20)},
	} {
		_, err := run(t, runner, imageTurn(t, true))
		if err == nil || !strings.Contains(err.Error(), "output byte limit") {
			t.Errorf("%s: err = %v, want the output byte limit", name, err)
		}
	}
}

// E3: the detail of a failed result, which reaches the operator log, holds no image data.
func TestClaudeFailureReportKeepsImagesOutOfTheError(t *testing.T) {
	t.Parallel()
	failed := header + resultLine("boom data:image/png;base64,"+imagePayload(8<<10), true)
	_, err := run(t, &streamRunner{stream: failed}, imageTurn(t, true))
	if err == nil || strings.Contains(err.Error(), imageMarker) || strings.Contains(err.Error(), "data:image") {
		t.Fatalf("err = %v, want a failure without image data", err)
	}
}

// E4: every turn that admits screenshots writes no session file, a task session included, and never resumes one; a text turn keeps its file.
func TestClaudeImageTurnsKeepNoSessionFile(t *testing.T) {
	t.Parallel()
	if !slices.Contains(claudecli.Args(imageTurn(t, true), "", false), "--no-session-persistence") {
		t.Fatal("a personal image turn runs with a session file")
	}
	if slices.Contains(claudecli.Args(imageTurn(t, false), "", false), "--no-session-persistence") {
		t.Fatal("a text turn lost its session file")
	}
	task := imageTurn(t, true)
	task.TaskSession = true
	if !slices.Contains(claudecli.Args(task, "", false), "--no-session-persistence") {
		t.Fatal("an image turn of a task session runs with a session file")
	}
	textTask := imageTurn(t, false)
	textTask.TaskSession = true
	if slices.Contains(claudecli.Args(textTask, "", false), "--no-session-persistence") {
		t.Fatal("a text turn of a task session lost the session file it is resumed from")
	}
	resume := imageTurn(t, true)
	resume.Mode, resume.NativeHandle = ports.TurnResume, "s0"
	runner := &streamRunner{stream: stream(0, 0, "ok")}
	if _, err := run(t, runner, resume); !errors.Is(err, ports.ErrNotStarted) || runner.limit != 0 {
		t.Fatalf("an image turn that would resume: err = %v, spawned = %t; want it refused before the CLI", err, runner.limit != 0)
	}
}

// E2 (review of 17 November): only the base64 data of the image blocks inside a tool result is charged to the images. A block without data, the
// escapes of the text beside an image, and a block of the same message outside the tool result stay charged as text.
func TestClaudeImageAllowanceChargesOnlyImageData(t *testing.T) {
	t.Parallel()
	quotes := strings.Repeat(`"`, 3<<20)
	line := func(blocks ...any) string {
		raw, _ := json.Marshal(map[string]any{"type": "user", "message": map[string]any{"role": "user", "content": blocks}})
		return string(raw) + "\n"
	}
	result := func(parts ...any) map[string]any {
		return map[string]any{"type": "tool_result", "tool_use_id": "q", "content": parts}
	}
	image := map[string]any{"type": "image", "source": map[string]any{"type": "base64", "media_type": "image/png", "data": imagePayload(1 << 10)}}
	for name, s := range map[string]string{
		"an image block without data":  line(result(map[string]any{"type": "text", "text": quotes}, map[string]any{"type": "image", "source": map[string]any{"type": "base64"}})),
		"escaped text beside an image": line(result(map[string]any{"type": "text", "text": quotes}, image)),
		"a block outside the result":   line(result(image), map[string]any{"type": "text", "text": strings.Repeat("t", 5<<20)}),
		// E2 (round 3): data that is no image, a source that is no base64 and a media type that is no image take no image allowance.
		"5 MiB of A":        line(result(map[string]any{"type": "image", "source": map[string]any{"type": "base64", "media_type": "image/png", "data": strings.Repeat("A", 5<<20)}})),
		"5 MiB of padding":  line(result(map[string]any{"type": "image", "source": map[string]any{"type": "base64", "media_type": "image/png", "data": strings.Repeat("=", 5<<20)}})),
		"a source by url":   line(result(map[string]any{"type": "image", "source": map[string]any{"type": "url", "media_type": "image/png", "data": imagePayload(5 << 20)}})),
		"a text media type": line(result(map[string]any{"type": "image", "source": map[string]any{"type": "base64", "media_type": "text/plain", "data": imagePayload(5 << 20)}})),
	} {
		if _, err := run(t, &streamRunner{stream: header + s + resultLine("ok", false)}, imageTurn(t, true)); err == nil || !strings.Contains(err.Error(), "output byte limit") {
			t.Errorf("%s: err = %v, want the output byte limit", name, err)
		}
	}
}
