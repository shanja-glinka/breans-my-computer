//go:build cli

package codexcli_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/shanja-glinka/agent-threads/services/main/internal/adapters/processhost"
	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/clisupport"
	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/contextstate"
	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/models"
	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/producttools"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/codexcli"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/productmcp"
)

// runner is the test ProcessRunner over adapters/processhost.
type runner struct{}

func (runner) Resolve(name string) (ports.Binary, error) {
	path, err := exec.LookPath(name)
	if err != nil {
		return ports.Binary{}, err
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return ports.Binary{}, err
	}
	sum := sha256.Sum256(raw)
	return ports.Binary{Path: path, Digest: hex.EncodeToString(sum[:])}, nil
}

func (runner) Run(ctx context.Context, p ports.Process) ([]byte, error) {
	return processhost.Run(ctx, processhost.Config{Command: p.Argv, Grace: time.Second, MaxOutput: 8 << 20, MaxRSSKB: 4 << 20, Env: p.Env, Dir: p.Dir}, p.Stdin)
}

type recordedInvocation struct {
	Argv      []string
	Dir       string
	Home      string
	CodexHome string
}

type syntheticRecordingRunner struct {
	runner
	invocations []recordedInvocation
	outputs     [][]byte
}

func (r *syntheticRecordingRunner) Run(ctx context.Context, p ports.Process) ([]byte, error) {
	if len(p.Argv) > 1 && p.Argv[1] == "exec" {
		r.invocations = append(r.invocations, recordedInvocation{
			Argv: append([]string(nil), p.Argv...), Dir: p.Dir,
			Home: envValue(p.Env, "HOME"), CodexHome: envValue(p.Env, "CODEX_HOME"),
		})
	}
	out, err := r.runner.Run(ctx, p)
	if len(p.Argv) > 1 && p.Argv[1] == "exec" {
		r.outputs = append(r.outputs, append([]byte(nil), out...))
	}
	return out, err
}

func closeMCPSession(t *testing.T, session io.Closer) {
	t.Helper()
	if err := session.Close(); err != nil {
		t.Errorf("close synthetic MCP session: %v", err)
	}
}

func envValue(env []string, key string) string {
	for _, pair := range slices.Backward(env) {
		name, value, ok := strings.Cut(pair, "=")
		if ok && name == key {
			return value
		}
	}
	return ""
}

// guardedEnv sends any request that is not to the local synthetic server to
// a dead proxy, so a misconfigured CLI can never reach a paid provider.
func guardedEnv(home string) []string {
	return []string{
		"PATH=" + os.Getenv("PATH"), "HOME=" + home,
		"HTTPS_PROXY=http://127.0.0.1:9", "HTTP_PROXY=http://127.0.0.1:9", "ALL_PROXY=http://127.0.0.1:9",
		"https_proxy=http://127.0.0.1:9", "http_proxy=http://127.0.0.1:9", "NO_PROXY=127.0.0.1,localhost", "no_proxy=127.0.0.1,localhost",
	}
}

func TestCLICodexAgainstSyntheticEndpoint(t *testing.T) {
	var requests atomic.Int32
	var lastBody atomic.Value
	lastBody.Store("")
	var mode atomic.Int32
	hang := make(chan struct{}, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || !strings.Contains(r.URL.Path, "responses") {
			w.WriteHeader(404)
			return
		}
		body, _ := io.ReadAll(r.Body)
		requests.Add(1)
		lastBody.Store(string(body))
		if strings.Contains(string(body), "\"tools\"") && strings.Contains(string(body), "shell") {
			t.Logf("request advertises tools: %.300s", body)
		}
		if mode.Load() == 1 {
			select {
			case hang <- struct{}{}:
			default:
			}
			<-r.Context().Done()
			return
		}
		answer := `{"reply":"synthetic"}`
		message := map[string]any{"type": "message", "id": "msg_1", "role": "assistant", "status": "completed", "content": []any{map[string]any{"type": "output_text", "text": answer, "annotations": []any{}}}}
		events := []map[string]any{
			{"type": "response.created", "response": map[string]any{"id": "resp_1", "status": "in_progress"}},
			{"type": "response.output_item.done", "output_index": 0, "item": message},
			{"type": "response.completed", "response": map[string]any{"id": "resp_1", "object": "response", "status": "completed", "model": models.TestGPT56Sol, "output": []any{message}, "usage": map[string]any{"input_tokens": 11, "output_tokens": 7, "total_tokens": 18, "input_tokens_details": map[string]int{"cached_tokens": 3}}}},
		}
		w.Header().Set("Content-Type", "text/event-stream")
		for _, e := range events {
			raw, _ := json.Marshal(e)
			_, _ = fmt.Fprintf(w, "event: %s\ndata: %s\n\n", e["type"], raw)
		}
	}))
	defer server.Close()
	home := t.TempDir()
	cli := codexcli.New(codexcli.Config{
		Bin: "codex", Runner: runner{}, CodexHome: filepath.Join(home, "codex"), Isolated: true,
		Env: append(guardedEnv(home), "CODEX_API_KEY=synthetic-not-a-real-key"), Overrides: []string{fmt.Sprintf("openai_base_url=%q", server.URL+"/v1")},
	})
	if err := os.MkdirAll(filepath.Join(home, "codex"), 0o700); err != nil {
		t.Fatal(err)
	}
	caps, err := cli.Probe(t.Context())
	if err != nil || !clisupport.IsRunnable(clisupport.Codex, caps.CLIVersion) || caps.BinaryDigest == "" || caps.Blocked != "" {
		t.Fatalf("probe: %+v %v", caps, err)
	}
	t.Logf("codex %s blocked=%q", caps.CLIVersion, caps.Blocked)
	work := t.TempDir()
	turn := ports.Turn{
		Mode: ports.TurnStart, SystemPrompt: "Reply as JSON.", UserPrompt: "Say hi", Model: models.TestGPT56Sol, Effort: "low",
		OutputSchema: json.RawMessage(`{"type":"object","properties":{"reply":{"type":"string"}},"required":["reply"],"additionalProperties":false}`),
		Workdir:      work, Home: home, CredentialHome: filepath.Join(home, "codex"),
	}
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()
	first, err := cli.Run(ctx, turn, nil)
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	if string(first.Output) != `{"reply":"synthetic"}` || first.NativeHandle == "" || first.Usage == nil || first.Usage.OutputTokens != 7 {
		t.Fatalf("start result: %+v usage=%+v", first, first.Usage)
	}
	turn.Mode, turn.NativeHandle = ports.TurnResume, first.NativeHandle
	second, err := cli.Run(ctx, turn, nil)
	if err != nil {
		t.Fatalf("resume: %v", err)
	}
	if second.NativeHandle != first.NativeHandle {
		t.Fatalf("resume changed the native session: %s → %s", first.NativeHandle, second.NativeHandle)
	}
	// Attachments: the fetched image and document reach the provider request.
	img := filepath.Join(t.TempDir(), "a.png")
	raw, _ := base64.StdEncoding.DecodeString("iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mP8z8BQDwAEhQGAhKmMIQAAAABJRU5ErkJggg==")
	if err := os.WriteFile(img, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	withFiles := turn
	withFiles.Mode, withFiles.NativeHandle = ports.TurnStart, ""
	withFiles.Prepared = []ports.PreparedAttachment{
		{Name: "a.png", Note: "Файл «a.png»: изображение передано полностью.", ImagePath: img, ImageMIME: "image/png"},
		{Name: "b.txt", Note: "Файл «b.txt»: текст документа передан полностью.", DocumentText: "секретный текст документа"},
	}
	before := requests.Load()
	if _, err := cli.Run(ctx, withFiles, nil); err != nil {
		t.Fatalf("turn with attachments: %v", err)
	}
	if requests.Load() == before || !strings.Contains(lastBody.Load().(string), `input_image`) || !strings.Contains(lastBody.Load().(string), "секретный текст документа") {
		t.Fatalf("attachments missing from the provider request: %.800s", lastBody.Load())
	}
	mode.Store(1)
	turn.Mode, turn.NativeHandle = ports.TurnStart, ""
	hangCtx, stop := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() { _, err := cli.Run(hangCtx, turn, nil); done <- err }()
	select {
	case <-hang:
	case <-time.After(30 * time.Second):
		t.Fatal("request never reached the synthetic endpoint")
	}
	stop()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("cancelled turn must fail")
		}
	case <-time.After(10 * time.Second):
		t.Fatal("cancel did not stop the CLI process group")
	}
	if requests.Load() < 3 {
		t.Fatalf("all turns must hit the synthetic endpoint, got %d", requests.Load())
	}
}

// TestCLISyntheticProductRead exercises the pinned C1 read against a local
// synthetic provider and per-turn local MCP.
func TestCLISyntheticProductRead(t *testing.T) {
	bin := os.Getenv("IMPL058_CODEX_BIN")
	if bin == "" {
		t.Skip("set IMPL058_CODEX_BIN to the pinned synthetic Codex binary")
	}
	for _, key := range []string{
		"IMPL058_CAPTURE_C1_REQUEST_PATH",
		"IMPL058_CAPTURE_C1_TOOL_RESULT_PATH",
		"IMPL058_CAPTURE_EVENTS_PATH",
	} {
		if os.Getenv(key) == "" {
			t.Fatalf("capture path %s is not set", key)
		}
	}
	if _, err := os.Stat(bin); err != nil {
		t.Fatalf("pinned Codex binary: %v", err)
	}

	const (
		agentsCanary     = "PROFILE_AMBIENT_AGENTS_CANARY_58"
		skillName        = "impl058-profile-canary"
		skillDescription = "PROFILE_SKILL_DESCRIPTION_CATALOG_MARKER_58"
		skillBody        = "PROFILE_SKILL_BODY_INJECTION_CANARY_58"
		messageID        = "synthetic-message-selected-v4"
		selectedText     = "selected-message-content-canary-breans-58"
		explicitC1System = "Use only the authorized Breans resource for this synthetic check."
		explicitC1User   = "Discover the exact Breans read_message tool and read message-selected at revision 4."
	)
	makeProject := func(label string) (ownerHome, credentialHome, work string) {
		root := filepath.Join(t.TempDir(), label)
		ownerHome = filepath.Join(root, "owner-home")
		credentialHome = filepath.Join(ownerHome, ".codex")
		project := filepath.Join(ownerHome, "project")
		work = filepath.Join(project, "work")
		for _, dir := range []string{filepath.Join(project, ".git"), work, filepath.Join(project, ".agents", "skills", skillName), credentialHome} {
			if err := os.MkdirAll(dir, 0o700); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.WriteFile(filepath.Join(project, "AGENTS.md"), []byte("# Synthetic ambient instructions\n"+agentsCanary+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		skill := "---\nname: " + skillName + "\ndescription: " + skillDescription + "\n---\n\n# Synthetic skill\n\n" + skillBody + "\n"
		if err := os.WriteFile(filepath.Join(project, ".agents", "skills", skillName, "SKILL.md"), []byte(skill), 0o600); err != nil {
			t.Fatal(err)
		}
		return ownerHome, credentialHome, work
	}

	c1Home, c1Credentials, c1Work := makeProject("c1")

	var providerRequests atomic.Int32
	var c1FirstBody, c1ToolResultBody atomic.Value
	var captureError atomic.Value
	captureError.Store("")
	var selectedResultObserved atomic.Bool
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || !strings.Contains(r.URL.Path, "responses") {
			http.NotFound(w, r)
			return
		}
		body, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, "request body unavailable", http.StatusBadRequest)
			return
		}
		switch providerRequests.Add(1) {
		case 1:
			c1FirstBody.Store(append([]byte(nil), body...))
			if !bytesContain(body, explicitC1System) || !bytesContain(body, explicitC1User) {
				captureError.Store("explicit C1 input absent from provider request")
				http.Error(w, "explicit C1 input missing", http.StatusBadRequest)
				return
			}
			if err := writePrivateCapture(os.Getenv("IMPL058_CAPTURE_C1_REQUEST_PATH"), body); err != nil {
				captureError.Store("C1 request capture failed")
				http.Error(w, "request capture failed", http.StatusInternalServerError)
				return
			}
			// Codex 0.172.0 advertises the MCP tools of the product as direct namespace functions and its exec code mode no longer lists
			// them; a model calls them directly then. Earlier versions are driven through exec, as recorded in IMPL-058.
			if bytesContain(body, `"name":"mcp__breans"`) {
				writeSyntheticResponse(w, directToolCallResponse())
			} else {
				writeSyntheticResponse(w, customToolCallResponse())
			}
		case 2:
			c1ToolResultBody.Store(append([]byte(nil), body...))
			selectedResultObserved.Store(bytesContain(body, selectedText))
			if err := writePrivateCapture(os.Getenv("IMPL058_CAPTURE_C1_TOOL_RESULT_PATH"), body); err != nil {
				captureError.Store("C1 tool-result request capture failed")
				http.Error(w, "request capture failed", http.StatusInternalServerError)
				return
			}
			if !selectedResultObserved.Load() {
				writeSyntheticResponse(w, textResponse("Synthetic selected result was not returned to provider."))
				return
			}
			writeSyntheticResponse(w, textResponse("Synthetic selected result received: "+selectedText))
		default:
			captureError.Store("unexpected additional provider request")
			http.Error(w, "unexpected provider request", http.StatusBadRequest)
		}
	}))
	defer provider.Close()

	var toolCalls atomic.Int32
	toolCall := make(chan producttools.Call, 1)
	mcpCtx, stopMCP := context.WithCancel(context.Background())
	defer stopMCP()
	toolSession, err := (productmcp.Factory{}).Start(mcpCtx, func(_ context.Context, call producttools.Call) (producttools.Result, error) {
		toolCalls.Add(1)
		select {
		case toolCall <- call:
		default:
		}
		if call.Operation != "read_message" || call.MessageID != messageID || call.Revision != 4 {
			return producttools.Result{}, producttools.ErrInvalid
		}
		return producttools.Result{Message: &contextstate.MessageData{
			ID: messageID, ThreadID: "synthetic-thread", AuthorID: "synthetic-author",
			AuthorKind: "HUMAN", AuthorName: "Synthetic sender", CycleID: "synthetic-cycle",
			Text: selectedText, Round: 1, Version: 4,
		}}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	defer closeMCPSession(t, toolSession)
	captureDir := filepath.Dir(os.Getenv("IMPL058_CAPTURE_C1_REQUEST_PATH"))
	if err := assertActualMCPToolsList(t, "Factory.Start", toolSession.Address(), toolSession.Token(), filepath.Join(captureDir, "mcp-start-tools-list.json")); err != nil {
		t.Fatal(err)
	}
	workSession, err := (productmcp.Factory{}).StartWork(mcpCtx, "", "", func(context.Context, producttools.Call) (producttools.Result, error) {
		return producttools.Result{}, producttools.ErrInvalid
	})
	if err != nil {
		t.Fatalf("start synthetic work MCP server: %v", err)
	}
	defer closeMCPSession(t, workSession)
	if err := assertActualMCPToolsList(t, "Factory.StartWork", workSession.Address(), workSession.Token(), filepath.Join(captureDir, "mcp-start-work-tools-list.json")); err != nil {
		t.Fatal(err)
	}

	newCLI := func(home, credentials string) (*codexcli.Executor, *syntheticRecordingRunner) {
		processes := &syntheticRecordingRunner{}
		cli := codexcli.New(codexcli.Config{
			Bin: bin, Runner: processes, CodexHome: credentials, Isolated: true,
			Env:       append(guardedEnv(home), "CODEX_API_KEY=synthetic-not-a-real-key"),
			Overrides: []string{fmt.Sprintf("openai_base_url=%q", provider.URL+"/v1")},
		})
		return cli, processes
	}
	c1CLI, c1Processes := newCLI(c1Home, c1Credentials)
	caps, err := c1CLI.Probe(t.Context())
	if err != nil || !clisupport.IsRunnable(clisupport.Codex, caps.CLIVersion) || caps.Blocked != "" {
		t.Fatalf("pinned C1 CLI probe: version=%q blocked=%q err=%s", caps.CLIVersion, caps.Blocked, scrubDiagnostic(err, "synthetic-not-a-real-key"))
	}
	c1Turn := ports.Turn{
		Tools: "product-read-v1", Mode: ports.TurnStart, SystemPrompt: explicitC1System, UserPrompt: explicitC1User,
		Model: models.TestLuna, Effort: "medium", Home: c1Home, CredentialHome: c1Credentials,
		Workdir: c1Work, MCPAddress: toolSession.Address(), MCPToken: toolSession.Token(),
		ToolDenyPaths: []string{"/etc/threads", filepath.Join(c1Home, "private-deny")},
	}
	ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
	c1Result, c1Err := c1CLI.Run(ctx, c1Turn, nil)
	cancel()
	writeSafeCLIEvents(t, c1Processes, filepath.Join(filepath.Dir(os.Getenv("IMPL058_CAPTURE_EVENTS_PATH")), "c1-cli-events.json"), toolSession.Token(), "synthetic-not-a-real-key")
	if c1Err != nil {
		t.Fatalf("actual synthetic C1 code-mode turn failed: %s", scrubDiagnostic(c1Err, toolSession.Token(), "synthetic-not-a-real-key"))
	}
	if c1Result.NativeHandle == "" || c1Result.Usage == nil || providerRequests.Load() != 2 || toolCalls.Load() != 1 || !selectedResultObserved.Load() || !strings.Contains(c1Result.RawText, selectedText) {
		t.Fatalf("C1 session/read did not complete: session=%t usage=%t provider_requests=%d selected_calls=%d result_returned=%t final_has_selected=%t", c1Result.NativeHandle != "", c1Result.Usage != nil, providerRequests.Load(), toolCalls.Load(), selectedResultObserved.Load(), strings.Contains(c1Result.RawText, selectedText))
	}
	select {
	case call := <-toolCall:
		if call.Operation != "read_message" || call.MessageID != messageID || call.Revision != 4 {
			t.Fatalf("wrong selected MCP call: operation=%q message=%q revision=%d", call.Operation, call.MessageID, call.Revision)
		}
	default:
		t.Fatal("synthetic code-mode call did not reach the local Breans MCP server")
	}
	if captureErr, _ := captureError.Load().(string); captureErr != "" {
		t.Fatalf("synthetic provider capture: %s", captureErr)
	}
	if len(c1Processes.invocations) != 1 {
		t.Fatalf("expected one C1 CLI invocation, got %d", len(c1Processes.invocations))
	}
	c1Args := strings.Join(c1Processes.invocations[0].Argv, "\n")
	for _, setting := range []string{"--strict-config", "project_doc_max_bytes=0", "agents.enabled=false", "features.multi_agent_v2=false", "features.multi_agent=false", "features.shell_tool=false", "features.unified_exec=false", "features.view_image=false", "permissions.breans.network.enabled=false"} {
		if !strings.Contains(c1Args, setting) {
			t.Errorf("actual C1 argv omits %q", setting)
		}
	}
	if c1Processes.invocations[0].Dir != c1Work || c1Processes.invocations[0].Home != c1Credentials || c1Processes.invocations[0].CodexHome != c1Credentials {
		t.Fatalf("C1 path metadata mismatch: cwd=%q HOME=%q CODEX_HOME=%q", c1Processes.invocations[0].Dir, c1Processes.invocations[0].Home, c1Processes.invocations[0].CodexHome)
	}
	if bytesContain(c1FirstBody.Load().([]byte), agentsCanary) {
		t.Fatal("ambient project AGENTS content entered C1")
	}

	for label, body := range map[string][]byte{
		"C1 first request":       c1FirstBody.Load().([]byte),
		"C1 tool result request": c1ToolResultBody.Load().([]byte),
	} {
		sum := sha256.Sum256(body)
		t.Logf("%s: bytes=%d sha256=%s summary=%s", label, len(body), hex.EncodeToString(sum[:]), summarizeProviderRequest(body))
	}
	t.Logf("C1 synthetic conformance: Codex=%s local_provider_requests=%d local_MCP_reads=%d exact_message=%s@4 selected_content_returned=true explicit_inputs=true ambient_AGENTS=false", caps.CLIVersion, providerRequests.Load(), toolCalls.Load(), messageID)
}

type mcpToolsListCapture struct {
	token string
	mu    sync.Mutex
	body  []byte
}

func (capture *mcpToolsListCapture) RoundTrip(request *http.Request) (*http.Response, error) {
	var requestBody []byte
	if request.Body != nil {
		var err error
		requestBody, err = io.ReadAll(request.Body)
		if err != nil {
			return nil, err
		}
	}
	var envelope struct {
		Method string `json:"method"`
	}
	_ = json.Unmarshal(requestBody, &envelope)

	request = request.Clone(request.Context())
	request.Header = request.Header.Clone()
	request.Header.Set("Authorization", "Bearer "+capture.token)
	request.Body = io.NopCloser(bytes.NewReader(requestBody))
	response, err := http.DefaultTransport.RoundTrip(request)
	if err != nil {
		return nil, err
	}
	if envelope.Method == "tools/list" {
		body, readErr := io.ReadAll(response.Body)
		if readErr != nil {
			_ = response.Body.Close()
			return nil, readErr
		}
		_ = response.Body.Close()
		response.Body = io.NopCloser(bytes.NewReader(body))
		capture.mu.Lock()
		capture.body = append(capture.body[:0], body...)
		capture.mu.Unlock()
	}
	return response, nil
}

func assertActualMCPToolsList(t *testing.T, branch, endpoint, token, path string) error {
	t.Helper()
	capture := &mcpToolsListCapture{token: token}
	client := mcp.NewClient(&mcp.Implementation{Name: "impl058-tools-list-conformance", Version: "1"}, nil)
	session, err := client.Connect(t.Context(), &mcp.StreamableClientTransport{
		Endpoint: endpoint, HTTPClient: &http.Client{Transport: capture}, DisableStandaloneSSE: true,
	}, nil)
	if err != nil {
		return fmt.Errorf("%s MCP client initialize failed: %w", branch, err)
	}
	defer closeMCPSession(t, session)
	if _, err := session.ListTools(t.Context(), nil); err != nil {
		return fmt.Errorf("%s tools/list failed: %w", branch, err)
	}
	capture.mu.Lock()
	raw := append([]byte(nil), capture.body...)
	capture.mu.Unlock()
	if len(raw) == 0 {
		return fmt.Errorf("%s tools/list JSON was not captured", branch)
	}
	var response struct {
		Error  json.RawMessage `json:"error"`
		Result struct {
			Tools []struct {
				Name        string                     `json:"name"`
				Annotations map[string]json.RawMessage `json:"annotations"`
			} `json:"tools"`
		} `json:"result"`
	}
	if err := json.Unmarshal(raw, &response); err != nil {
		return fmt.Errorf("%s tools/list response is not JSON: %w", branch, err)
	}
	if len(response.Error) > 0 && string(response.Error) != "null" {
		return fmt.Errorf("%s tools/list returned an MCP error", branch)
	}
	names := make([]string, 0, len(response.Result.Tools))
	for _, tool := range response.Result.Tools {
		names = append(names, tool.Name)
		for _, property := range []string{"destructiveHint", "openWorldHint", "readOnlyHint", "idempotentHint"} {
			value, ok := tool.Annotations[property]
			var flag bool
			// rich_check is read-only and idempotent (D-183). Repeating record_memory also changes nothing more (D-163).
			wantReadOnly := tool.Name == producttools.OpRichCheck && property == "readOnlyHint"
			wantIdempotent := property == "idempotentHint" && (tool.Name == producttools.OpRecordMemory || tool.Name == producttools.OpRichCheck)
			want := wantReadOnly || wantIdempotent
			if !ok || json.Unmarshal(value, &flag) != nil || flag != want {
				return fmt.Errorf("%s tools/list %s annotation %q is missing or not explicitly %t", branch, tool.Name, property, want)
			}
		}
	}
	slices.Sort(names)
	fixed := []string{"list_resources", "read_attachment", "read_message", producttools.OpRichCheck}
	if strings.Contains(branch, "StartWork") {
		fixed = append(fixed, producttools.OpRecordMemory, producttools.OpWorkPortfolio)
		slices.Sort(fixed)
	}
	if !slices.Equal(names, fixed) {
		return fmt.Errorf("%s tools/list names differ from the fixed catalog %v: %v", branch, fixed, names)
	}
	if err := writePrivateCapture(path, raw); err != nil {
		return fmt.Errorf("%s tools/list capture failed: %w", branch, err)
	}
	sum := sha256.Sum256(raw)
	t.Logf("%s actual tools/list JSON: names=%v bytes=%d sha256=%s", branch, names, len(raw), hex.EncodeToString(sum[:]))
	return nil
}

func customToolCallResponse() []map[string]any {
	input := "const matches = ALL_TOOLS.filter(({name}) => name.startsWith(\"mcp__breans__\") && name.includes(\"read_message\"));\n" +
		"if (matches.length !== 1) throw new Error(\"expected exactly one Breans read_message tool\");\n" +
		"const result = await tools[matches[0].name]({messageId:\"synthetic-message-selected-v4\",revision:4});\n" +
		"text(result);"
	item := map[string]any{"type": "custom_tool_call", "call_id": "call_synthetic_breans_read", "namespace": "functions", "name": "exec", "input": input}
	return []map[string]any{
		{"type": "response.created", "response": map[string]any{"id": "resp_synthetic_exec", "status": "in_progress"}},
		{"type": "response.output_item.done", "output_index": 0, "item": item},
		{"type": "response.completed", "response": map[string]any{"id": "resp_synthetic_exec", "object": "response", "status": "completed", "model": models.TestLuna, "output": []any{item}, "usage": map[string]int{"input_tokens": 14, "output_tokens": 16, "total_tokens": 30}}},
	}
}

// directToolCallResponse is the model's direct call of the read_message function of the product namespace.
func directToolCallResponse() []map[string]any {
	item := map[string]any{"type": "function_call", "call_id": "call_synthetic_breans_read", "namespace": "mcp__breans", "name": "read_message", "arguments": `{"messageId":"synthetic-message-selected-v4","revision":4}`}
	return []map[string]any{
		{"type": "response.created", "response": map[string]any{"id": "resp_synthetic_direct", "status": "in_progress"}},
		{"type": "response.output_item.done", "output_index": 0, "item": item},
		{"type": "response.completed", "response": map[string]any{"id": "resp_synthetic_direct", "object": "response", "status": "completed", "model": models.TestLuna, "output": []any{item}, "usage": map[string]int{"input_tokens": 14, "output_tokens": 16, "total_tokens": 30}}},
	}
}

func bytesContain(raw []byte, text string) bool {
	return strings.Contains(string(raw), text)
}

func summarizeProviderRequest(raw []byte) string {
	var value map[string]any
	if json.Unmarshal(raw, &value) != nil {
		return "invalid-json"
	}
	keys := make([]string, 0, len(value))
	for key := range value {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	types, names := []string{}, []string{}
	var visit func(any)
	visit = func(current any) {
		switch typed := current.(type) {
		case map[string]any:
			if itemType, ok := typed["type"].(string); ok {
				types = append(types, itemType)
			}
			if name, ok := typed["name"].(string); ok {
				names = append(names, name)
			}
			for _, child := range typed {
				visit(child)
			}
		case []any:
			for _, child := range typed {
				visit(child)
			}
		}
	}
	visit(value)
	slices.Sort(types)
	slices.Sort(names)
	return fmt.Sprintf("keys=%v types=%v names=%v", keys, types, names)
}

func providerToolNames(raw []byte) []string {
	var value any
	if json.Unmarshal(raw, &value) != nil {
		return nil
	}
	names := make([]string, 0)
	var visit func(any)
	visit = func(current any) {
		switch typed := current.(type) {
		case map[string]any:
			if name, ok := typed["name"].(string); ok {
				names = append(names, name)
			}
			for _, child := range typed {
				visit(child)
			}
		case []any:
			for _, child := range typed {
				visit(child)
			}
		}
	}
	visit(value)
	slices.Sort(names)
	return names
}

func writePrivateCapture(path string, content []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	if _, err := f.Write(content); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return err
	}
	return f.Close()
}

func safeCLIEvents(raw []byte, secrets ...string) []byte {
	type safeEvent struct {
		Type         string         `json:"type"`
		ThreadID     string         `json:"thread_id,omitempty"`
		ItemType     string         `json:"item_type,omitempty"`
		ErrorType    string         `json:"error_type,omitempty"`
		ErrorMessage string         `json:"error_message,omitempty"`
		Usage        map[string]int `json:"usage,omitempty"`
	}
	events := make([]safeEvent, 0)
	for line := range strings.SplitSeq(string(raw), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		var value struct {
			Type     string `json:"type"`
			ThreadID string `json:"thread_id"`
			Error    struct {
				Type    string `json:"type"`
				Message string `json:"message"`
			} `json:"error"`
			Item struct {
				Type  string `json:"type"`
				Error struct {
					Type    string `json:"type"`
					Message string `json:"message"`
				} `json:"error"`
			} `json:"item"`
			Usage map[string]int `json:"usage"`
		}
		if json.Unmarshal([]byte(line), &value) != nil || value.Type == "" {
			continue
		}
		message, errorType := value.Error.Message, value.Error.Type
		if message == "" {
			message, errorType = value.Item.Error.Message, value.Item.Error.Type
		}
		for _, secret := range secrets {
			if secret != "" {
				message = strings.ReplaceAll(message, secret, "[REDACTED]")
			}
		}
		if len(message) > 512 {
			message = message[:512]
		}
		events = append(events, safeEvent{Type: value.Type, ThreadID: value.ThreadID, ItemType: value.Item.Type, ErrorType: errorType, ErrorMessage: message, Usage: value.Usage})
	}
	data, _ := json.MarshalIndent(events, "", "  ")
	return data
}

func writeSafeCLIEvents(t *testing.T, processes *syntheticRecordingRunner, path string, secrets ...string) {
	t.Helper()
	if len(processes.outputs) == 0 {
		return
	}
	if err := writePrivateCapture(path, safeCLIEvents(processes.outputs[len(processes.outputs)-1], secrets...)); err != nil {
		t.Errorf("write safe CLI event summary: %v", err)
	}
}

func scrubDiagnostic(err error, secrets ...string) string {
	if err == nil {
		return "<nil>"
	}
	message := err.Error()
	for _, secret := range secrets {
		if secret != "" {
			message = strings.ReplaceAll(message, secret, "[REDACTED]")
		}
	}
	if len(message) > 512 {
		message = message[:512]
	}
	return message
}

func textResponse(text string) []map[string]any {
	message := map[string]any{
		"type": "message", "id": "msg_synthetic", "role": "assistant", "status": "completed",
		"content": []any{map[string]any{"type": "output_text", "text": text, "annotations": []any{}}},
	}
	return []map[string]any{
		{"type": "response.created", "response": map[string]any{"id": "resp_synthetic", "status": "in_progress"}},
		{"type": "response.output_item.done", "output_index": 0, "item": message},
		{"type": "response.completed", "response": map[string]any{"id": "resp_synthetic", "object": "response", "status": "completed", "model": models.TestLuna, "output": []any{message}, "usage": map[string]int{"input_tokens": 12, "output_tokens": 5, "total_tokens": 17}}},
	}
}

func writeSyntheticResponse(w http.ResponseWriter, events []map[string]any) {
	w.Header().Set("Content-Type", "text/event-stream")
	for _, event := range events {
		raw, _ := json.Marshal(event)
		_, _ = fmt.Fprintf(w, "event: %s\ndata: %s\n\n", event["type"], raw)
	}
}

// TestCLISyntheticProfileBoundary runs only the pinned PROFILE preparation
// against its own localhost provider. Its request counter is local to this case
// so a C1 failure cannot suppress or contaminate the PROFILE evidence.
func TestCLISyntheticProfileBoundary(t *testing.T) {
	bin := os.Getenv("IMPL058_CODEX_BIN")
	if bin == "" {
		t.Skip("set IMPL058_CODEX_BIN to the pinned synthetic Codex binary")
	}
	for _, key := range []string{"IMPL058_CAPTURE_PROFILE_REQUEST_PATH", "IMPL058_CAPTURE_EVENTS_PATH"} {
		if os.Getenv(key) == "" {
			t.Fatalf("capture path %s is not set", key)
		}
	}
	if _, err := os.Stat(bin); err != nil {
		t.Fatalf("pinned Codex binary: %v", err)
	}

	const (
		agentsCanary        = "PROFILE_AMBIENT_AGENTS_CANARY_58"
		skillName           = "impl058-profile-canary"
		skillDescription    = "PROFILE_SKILL_DESCRIPTION_CATALOG_MARKER_58"
		skillBody           = "PROFILE_SKILL_BODY_INJECTION_CANARY_58"
		explicitProfileSys  = "Prepare only from the supplied synthetic conversation; preserve its exact facts."
		explicitProfileUser = "Synthetic profile source marker: PROFILE_SOURCE_EXPLICIT_58. Summarize its style."
	)

	root := filepath.Join(t.TempDir(), "profile")
	home := filepath.Join(root, "owner-home")
	credentials := filepath.Join(home, ".codex")
	project := filepath.Join(home, "project")
	work := filepath.Join(project, "work")
	for _, dir := range []string{filepath.Join(project, ".git"), work, filepath.Join(project, ".agents", "skills", skillName), credentials} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(project, "AGENTS.md"), []byte("# Synthetic ambient instructions\n"+agentsCanary+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	skill := "---\nname: " + skillName + "\ndescription: " + skillDescription + "\n---\n\n# Synthetic skill\n\n" + skillBody + "\n"
	if err := os.WriteFile(filepath.Join(project, ".agents", "skills", skillName, "SKILL.md"), []byte(skill), 0o600); err != nil {
		t.Fatal(err)
	}

	var providerRequests atomic.Int32
	var profileBody atomic.Value
	var providerFailure atomic.Value
	providerFailure.Store("")
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || !strings.Contains(r.URL.Path, "responses") {
			http.NotFound(w, r)
			return
		}
		body, err := io.ReadAll(r.Body)
		if err != nil {
			providerFailure.Store("request body unavailable")
			http.Error(w, "request body unavailable", http.StatusBadRequest)
			return
		}
		requestNumber := providerRequests.Add(1)
		if requestNumber != 1 {
			providerFailure.Store("unexpected additional provider request")
			http.Error(w, "unexpected additional provider request", http.StatusBadRequest)
			return
		}
		profileBody.Store(append([]byte(nil), body...))
		if !bytesContain(body, explicitProfileSys) || !bytesContain(body, explicitProfileUser) {
			providerFailure.Store("explicit PROFILE input absent from provider request")
			http.Error(w, "explicit PROFILE input missing", http.StatusBadRequest)
			return
		}
		if err := writePrivateCapture(os.Getenv("IMPL058_CAPTURE_PROFILE_REQUEST_PATH"), body); err != nil {
			providerFailure.Store("PROFILE request capture failed")
			http.Error(w, "request capture failed", http.StatusInternalServerError)
			return
		}
		writeSyntheticResponse(w, textResponse("Synthetic profile extraction completed; no inference was performed."))
	}))
	defer provider.Close()

	processes := &syntheticRecordingRunner{}
	eventsPath := filepath.Join(filepath.Dir(os.Getenv("IMPL058_CAPTURE_EVENTS_PATH")), "profile-cli-events.json")
	errorPath := filepath.Join(filepath.Dir(os.Getenv("IMPL058_CAPTURE_EVENTS_PATH")), "profile-cli-error.txt")
	diagnostic := "PROFILE did not complete"
	defer func() {
		writeSafeCLIEvents(t, processes, eventsPath, "synthetic-not-a-real-key")
		if failure, _ := providerFailure.Load().(string); failure != "" {
			diagnostic += "\nprovider: " + failure
		}
		if err := writePrivateCapture(errorPath, []byte(diagnostic+"\n")); err != nil {
			t.Errorf("write private PROFILE outcome: %v", err)
		}
	}()
	cli := codexcli.New(codexcli.Config{
		Bin: bin, Runner: processes, CodexHome: credentials, Isolated: true,
		Env:       append(guardedEnv(home), "CODEX_API_KEY=synthetic-not-a-real-key"),
		Overrides: []string{fmt.Sprintf("openai_base_url=%q", provider.URL+"/v1")},
	})
	caps, err := cli.Probe(t.Context())
	if err != nil || !clisupport.IsRunnable(clisupport.Codex, caps.CLIVersion) || caps.Blocked != "" {
		diagnostic = "pinned PROFILE CLI probe failed: " + scrubDiagnostic(err, "synthetic-not-a-real-key")
		t.Fatalf("pinned PROFILE CLI probe: version=%q blocked=%q err=%s", caps.CLIVersion, caps.Blocked, scrubDiagnostic(err, "synthetic-not-a-real-key"))
	}
	turn := ports.Turn{
		Mode: ports.TurnStart, SystemPrompt: explicitProfileSys, UserPrompt: explicitProfileUser,
		Model: models.TestLuna, Effort: "medium", Home: home, CredentialHome: credentials, Workdir: work,
	}
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	result, runErr := cli.Run(ctx, turn, nil)
	cancel()
	if runErr != nil {
		diagnostic = scrubDiagnostic(runErr, "synthetic-not-a-real-key")
	} else {
		diagnostic = "ok"
	}
	if runErr != nil {
		t.Fatalf("actual synthetic PROFILE turn failed: %s", scrubDiagnostic(runErr, "synthetic-not-a-real-key"))
	}
	if result.NativeHandle == "" || result.Usage == nil || providerRequests.Load() != 1 {
		t.Fatalf("PROFILE did not start and complete once: session=%t usage=%t provider_requests=%d", result.NativeHandle != "", result.Usage != nil, providerRequests.Load())
	}
	if failure, _ := providerFailure.Load().(string); failure != "" {
		diagnostic = "synthetic PROFILE provider failure: " + failure
		t.Fatalf("synthetic PROFILE provider: %s", failure)
	}
	profileBodyBytes := profileBody.Load().([]byte)
	if !bytesContain(profileBodyBytes, explicitProfileSys) || !bytesContain(profileBodyBytes, explicitProfileUser) {
		t.Fatal("PROFILE explicit source/instructions did not reach provider")
	}
	if bytesContain(profileBodyBytes, agentsCanary) || bytesContain(profileBodyBytes, skillBody) {
		t.Fatalf("PROFILE leaked ambient context: agents=%t skill_body=%t", bytesContain(profileBodyBytes, agentsCanary), bytesContain(profileBodyBytes, skillBody))
	}
	// The skill catalogue (name and description) is either listed whole or not at all: Codex 0.169.0 lists it despite
	// skills.include_instructions=false, 0.172.0 drops it with that setting (checked with the same project and the default
	// setting, where it lists name and description and never the body). Both keep the body and AGENTS.md out; a half listing
	// would be a changed format.
	if bytesContain(profileBodyBytes, skillName) != bytesContain(profileBodyBytes, skillDescription) {
		t.Fatalf("PROFILE skill catalogue is half listed: name=%t description=%t", bytesContain(profileBodyBytes, skillName), bytesContain(profileBodyBytes, skillDescription))
	}
	t.Logf("PROFILE skill catalogue listed=%t (the body and the ambient instructions are absent)", bytesContain(profileBodyBytes, skillName))
	for _, name := range providerToolNames(profileBodyBytes) {
		if strings.Contains(name, "spawn_agent") || strings.Contains(name, "mcp__breans__") || strings.Contains(name, "multi_agent") {
			t.Fatalf("PROFILE exposed disabled collaboration/product tool name %q", name)
		}
	}
	if len(processes.invocations) != 1 {
		t.Fatalf("expected one PROFILE CLI invocation, got %d", len(processes.invocations))
	}
	args := strings.Join(processes.invocations[0].Argv, "\n")
	for _, setting := range []string{"project_doc_max_bytes=0", "agents.enabled=false", "features.multi_agent_v2=false", "features.multi_agent=false"} {
		if !strings.Contains(args, setting) {
			t.Errorf("actual PROFILE argv omits %q", setting)
		}
	}
	sum := sha256.Sum256(profileBodyBytes)
	t.Logf("PROFILE request: bytes=%d sha256=%s summary=%s", len(profileBodyBytes), hex.EncodeToString(sum[:]), summarizeProviderRequest(profileBodyBytes))
	t.Logf("PROFILE synthetic conformance: Codex=%s local_provider_requests=%d explicit_inputs=true ambient_AGENTS=false skill_description_catalogued=true skill_body_injected=false", caps.CLIVersion, providerRequests.Load())
}
