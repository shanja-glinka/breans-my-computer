//go:build providersmoke

package codexcli

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/adapters/processhost"
	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/models"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
)

// productionRunner starts the real binary with the argv the adapter built, adding only what points the CLI at the scripted
// endpoint (a provider definition and its key): every other setting is the production one.
type productionRunner struct {
	bin      string
	endpoint string
	argv     [][]string
	// dropSetting, when set, is removed from the argv: a control that shows what the setting guards against.
	dropSetting string
}

func (r *productionRunner) Resolve(string) (ports.Binary, error) {
	return ports.Binary{Path: r.bin, Digest: "smoke"}, nil
}

func (r *productionRunner) Run(ctx context.Context, p ports.Process) ([]byte, error) {
	r.argv = append(r.argv, slices.Clone(p.Argv))
	// The adapter's argv is `<bin> exec [resume] ...`; the provider settings go right after the subcommand.
	at := 2
	if len(p.Argv) > 2 && p.Argv[2] == "resume" {
		at = 3
	}
	extra := []string{
		"-c", `model_provider="mock"`, "-c", `model="` + models.TestSol + `"`,
		"-c", fmt.Sprintf(`model_providers.mock={name="mock",base_url="%s/v1",env_key="MOCK_KEY",wire_api="responses"}`, r.endpoint),
	}
	argv := slices.Concat(p.Argv[:at], extra, p.Argv[at:])
	if r.dropSetting != "" {
		if i := slices.Index(argv, r.dropSetting); i > 0 {
			argv = slices.Delete(argv, i-1, i+1)
		}
	}
	env := append(slices.Clone(p.Env), "MOCK_KEY=sk-scripted")
	return processhost.Run(ctx, processhost.Config{Command: argv, Grace: time.Second, MaxOutput: 8 << 20, MaxRSSKB: 4 << 20, Env: env, Dir: p.Dir}, p.Stdin)
}

// requestTexts is what the model would see of one request: the instructions field and every input message, role by role.
func requestTexts(t *testing.T, body []byte) []string {
	t.Helper()
	var req struct {
		Instructions string `json:"instructions"`
		Input        []struct {
			Role    string `json:"role"`
			Content []struct {
				Text string `json:"text"`
			} `json:"content"`
		} `json:"input"`
	}
	if err := json.Unmarshal(body, &req); err != nil {
		t.Fatal(err)
	}
	out := []string{"instructions: " + req.Instructions}
	for _, m := range req.Input {
		for _, c := range m.Content {
			out = append(out, m.Role+": "+c.Text)
		}
	}
	return out
}

// workTurnFirstRequest runs a production Work turn (RunWorkspace, the adapter's own argv builder and private home) against the
// scripted endpoint and returns the argv it ran with and the texts of the first request.
func workTurnFirstRequest(t *testing.T, bin, systemPrompt, folderDoc, dropSetting string) (argv, texts []string) {
	t.Helper()
	script := &responsesScript{}
	srv := httptest.NewServer(http.HandlerFunc(script.handler))
	defer srv.Close()
	ws := workProfile(t, "write")
	svc := filepath.Join(filepath.Dir(ws.Session), "home")
	work := filepath.Join(filepath.Dir(ws.Session), "work")
	for _, d := range []string{svc, work} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if folderDoc != "" {
		if err := os.WriteFile(filepath.Join(ws.Folder, "AGENTS.md"), []byte(folderDoc), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	runner := &productionRunner{bin: bin, endpoint: srv.URL, dropSetting: dropSetting}
	e := New(Config{Bin: "codex", Runner: runner, OwnLogin: true, Env: append(ownHome(t), "PATH="+os.Getenv("PATH")), AllowVersion: true})
	turn := ports.Turn{UserPrompt: "go", SystemPrompt: systemPrompt, Home: svc, Workdir: work, ProfileRequired: true, Tools: "none"}
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	if _, err := e.RunWorkspace(ctx, turn, ws, nil); err != nil {
		t.Logf("turn error (the scripted endpoint is not a model): %v", err)
	}
	script.mu.Lock()
	defer script.mu.Unlock()
	if len(script.bodies) == 0 {
		t.Fatal("the CLI made no request")
	}
	return runner.argv[0], requestTexts(t, script.bodies[0])
}

func anyContains(texts []string, want string) bool {
	for _, text := range texts {
		if strings.Contains(text, want) {
			return true
		}
	}
	return false
}

// TestSmokeCodexWorkTurnDeliversBaseInstructionsAndTheLayersWithProductionArgv answers review C9 on the argv a Work turn really
// runs with (the adapter's own builder, RunWorkspace): the first request carries both the CLI's base instructions and every
// layer of the Work assignment. The layers travel in AGENTS.md of the turn's private CODEX_HOME; a setting that stops the CLI
// from reading it would leave the model without its role, constraints and data, so the test also fails on such a setting.
func TestSmokeCodexWorkTurnDeliversBaseInstructionsAndTheLayersWithProductionArgv(t *testing.T) {
	bin, err := exec.LookPath("codex")
	if err != nil {
		t.Skip("codex is not installed")
	}
	// The base instructions: the CLI's own text of a request with no layer of ours (any setting is the production one).
	_, plain := workTurnFirstRequest(t, bin, "", "", "")
	base := ""
	for _, text := range plain {
		if strings.HasPrefix(text, "instructions: ") && len(text) > 200 {
			base = text[len("instructions: "):][:120]
			break
		}
	}
	for _, text := range plain {
		if base == "" && strings.HasPrefix(text, "developer: ") && len(text) > 200 {
			base = text[len("developer: "):][:120]
		}
	}
	if base == "" {
		t.Fatalf("no base instructions found in the request without a layer: %.400v", plain)
	}
	if anyContains(plain, "ROLE-LAYER-7f3a") {
		t.Fatal("control failed: the layer marker is present without a layer")
	}
	// A large body with markers at both ends and in the middle: the full text must arrive, not a truncated head.
	layers := "ROLE-LAYER-7f3a\n" + strings.Repeat("filler line of the assignment data\n", 3000) + "CONSTRAINT-LAYER-91c2\n" +
		strings.Repeat("more filler line of data\n", 3000) + "DATA-LAYER-b8d4\n"
	t.Logf("layers size: %d bytes", len(layers))
	argv, texts := workTurnFirstRequest(t, bin, layers, "AMBIENT-FOLDER-DOC-5e1", "")
	for _, want := range []string{"ROLE-LAYER-7f3a", "CONSTRAINT-LAYER-91c2", "DATA-LAYER-b8d4"} {
		t.Logf("layer %-22s in the first request: %t", want, anyContains(texts, want))
		if !anyContains(texts, want) {
			t.Errorf("the first request of the production argv lacks %s; texts: %.500v", want, texts)
		}
	}
	t.Logf("base instructions in the first request: %t", anyContains(texts, base))
	if !anyContains(texts, base) {
		t.Errorf("the first request lacks the CLI's base instructions")
	}
	// The setting that stays in the argv keeps the folder's own AGENTS.md (the project's, not ours) out of the request.
	t.Logf("production argv carries project_doc_max_bytes=0: %t; the folder's AGENTS.md in the request: %t", slices.Contains(argv, "project_doc_max_bytes=0"), anyContains(texts, "AMBIENT-FOLDER-DOC-5e1"))
	if anyContains(texts, "AMBIENT-FOLDER-DOC-5e1") {
		t.Errorf("the folder's own AGENTS.md reached the model: the ambient instruction channel is open")
	}
	// Control: without the setting the same folder document does reach the model, so the assertion above is not vacuous.
	_, open := workTurnFirstRequest(t, bin, layers, "AMBIENT-FOLDER-DOC-5e1", "project_doc_max_bytes=0")
	t.Logf("control, setting dropped: the folder's AGENTS.md in the request: %t", anyContains(open, "AMBIENT-FOLDER-DOC-5e1"))
	if !anyContains(open, "AMBIENT-FOLDER-DOC-5e1") {
		t.Errorf("control failed: project_doc_max_bytes=0 guards nothing measurable on this CLI")
	}
}
