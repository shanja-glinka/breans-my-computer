package hostworker

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	orch "github.com/shanja-glinka/agent-threads/services/main/internal/domain/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/producttools"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workerprofilev1"
	ws1 "github.com/shanja-glinka/agent-threads/services/main/internal/wire/worksessionv1"
)

// wpSecret is the value of the one secret the test profile uses. It must never reach argv, the environment, a settings file
// or a log of the host, and the launch fake and the runtime fake check that it does not.
const wpSecret = "docs-SECRET-7f3a"

// eventLog records the order of the steps of one start.
type eventLog struct {
	mu     sync.Mutex
	events []string
}

func (l *eventLog) add(e string) {
	l.mu.Lock()
	l.events = append(l.events, e)
	l.mu.Unlock()
}

func (l *eventLog) all() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.events)
}

// orderedRuntime records the start of a session in the event log and keeps its spec.
type orderedRuntime struct {
	ports.WorkSessionRuntime
	log  *eventLog
	spec ports.WorkSessionSpec
}

func (r *orderedRuntime) List(context.Context) ([]orch.LiveWorkSession, error) { return nil, nil }

func (r *orderedRuntime) Start(_ context.Context, s ports.WorkSessionSpec) error {
	r.log.add("start")
	r.spec = s
	return nil
}

// profileSource is the host's view of the snapshot a session records; it counts its calls.
type profileSource struct {
	profile ports.WorkSessionProfile
	err     error
	calls   int
}

func (s *profileSource) WorkSessionProfile(context.Context, string, orch.WorkerProfileRef) (ports.WorkSessionProfile, error) {
	s.calls++
	if s.err != nil {
		return ports.WorkSessionProfile{}, s.err
	}
	return s.profile, nil
}

// routeSession is a listener of a profile session: it records the route installations and closures.
type routeSession struct {
	log            *eventLog
	installErr     error
	installs       [][]ports.ExternalServer
	closed         int
	closedExternal int
}

func (s *routeSession) Address() string   { return "http://127.0.0.1:4567/mcp" }
func (s *routeSession) Token() string     { return strings.Repeat("c", 64) }
func (s *routeSession) Initialized() bool { return false }
func (s *routeSession) Close() error      { s.closed++; return nil }
func (s *routeSession) CloseExternal()    { s.closedExternal++ }

func (s *routeSession) InstallExternal(_ context.Context, servers []ports.ExternalServer) error {
	s.log.add("install")
	if s.installErr != nil {
		return s.installErr
	}
	s.installs = append(s.installs, servers)
	return nil
}

// plainSession is a listener without routes, the product catalogue only.
type plainSession struct{}

func (plainSession) Address() string   { return "http://127.0.0.1:4568/mcp" }
func (plainSession) Token() string     { return strings.Repeat("d", 64) }
func (plainSession) Initialized() bool { return false }
func (plainSession) Close() error      { return nil }

// workerTools is the product-tool factory of the tests: a route session for a profile start, a plain one otherwise.
type workerTools struct {
	log        *eventLog
	startErr   error
	installErr error
	routes     []*routeSession
	modes      []string
	plain      int
}

func (f *workerTools) StartWork(context.Context, string, string, func(context.Context, producttools.Call) (producttools.Result, error)) (ports.WorkToolSession, error) {
	f.plain++
	return plainSession{}, nil
}

func (f *workerTools) StartWorkServers(_ context.Context, o ports.WorkToolServerOptions) (ports.WorkToolRouteSession, error) {
	f.modes = append(f.modes, o.Mode)
	if f.startErr != nil {
		return nil, f.startErr
	}
	s := &routeSession{log: f.log, installErr: f.installErr}
	f.routes = append(f.routes, s)
	return s, nil
}

// workerCall is one call of the profile launch fake.
type workerCall struct {
	args   ws1.StartArgs
	launch orch.WorkerLaunch
	mcp    []byte
}

// profileLauncher is a launcher with a profile launch: it records the calls and refuses or accepts them, and its plain launch
// is the one a session without a profile takes.
type profileLauncher struct {
	log      *eventLog
	err      error
	settings []byte
	calls    []workerCall
}

func (l *profileLauncher) Launch(ws1.StartArgs, string, string, string) (ports.InteractiveLaunch, error) {
	return ports.InteractiveLaunch{Argv: []string{"/usr/bin/codex", "--plain"}, CredentialHomeEnv: "CODEX_HOME"}, nil
}

func (l *profileLauncher) PrivateFiles(string) []string { return nil }

func (l *profileLauncher) LaunchWorker(args ws1.StartArgs, _, _, _ string, w orch.WorkerLaunch) (ports.InteractiveLaunch, error) {
	// The adapter builds the MCP file from the session listener (IMPL-059 D18); this fake writes the same document for the assertions.
	bearer := `"headers":{"Authorization":"Bearer ` + args.ProductMCPToken + `"}`
	mcp := []byte(`{"mcpServers":{"breans":{"type":"http","url":"http://127.0.0.1:4567/mcp","alwaysLoad":true,` + bearer + `},"docs":{"type":"http","url":"http://127.0.0.1:4567/mcp/workers/docs",` + bearer + `}}}`)
	l.calls = append(l.calls, workerCall{args: args, launch: w, mcp: mcp})
	if l.err != nil {
		return ports.InteractiveLaunch{}, l.err
	}
	return ports.InteractiveLaunch{Argv: []string{"/usr/bin/codex", "-c", `mcp_servers.docs.url="http://127.0.0.1:4567/mcp/workers/docs"`}, CredentialHomeEnv: "CODEX_HOME", ProfileSettings: l.settings, ProfileMCP: mcp}, nil
}

// testWorkerDoc is a profile with a read-only server that carries a secret header, a write-only server, an instruction text and
// one whitelisted key per executor.
func testWorkerDoc() orch.ResolvedWorkerProfile {
	return orch.ResolvedWorkerProfile{
		Instructions: "Use the tracker.",
		MCPServers: map[string]orch.MCPServer{
			"docs": {
				Enabled: true, Transport: orch.MCPTransportHTTP, URL: "https://docs.example.com/mcp",
				Headers: map[string]orch.SecretRef{"Authorization": {ID: "docs_key", Version: 1}}, Tools: []string{"search", "read"}, ReadOnly: true,
			},
			"tracker": {Enabled: true, Transport: orch.MCPTransportHTTP, URL: "https://tracker.example.com/mcp", Tools: []string{"create_issue"}},
		},
		CLI: map[string]map[string]any{"codex": {"model_verbosity": "low"}, "claude": {"includeCoAuthoredBy": false}},
	}
}

// testWorkerProfile is the snapshot a host fetches for doc under ref, with the one secret the document names.
func testWorkerProfile(t *testing.T, doc orch.ResolvedWorkerProfile) (orch.WorkerProfileRef, ports.WorkSessionProfile) {
	t.Helper()
	digest, err := orch.WorkerProfileDigest(doc)
	if err != nil {
		t.Fatal(err)
	}
	ref := orch.WorkerProfileRef{ID: "research", Version: 2, Digest: digest}
	return ref, ports.WorkSessionProfile{
		Ref: ref, Document: doc,
		Secrets: []ports.WorkSessionProfileSecret{{Secret: orch.SecretRef{ID: "docs_key", Version: 1}, Value: []byte(wpSecret)}},
	}
}

// newProfileSessions builds the host side with the given launcher, tools, profile source and runtime.
func newProfileSessions(t *testing.T, launcher ports.InteractiveLauncher, tools ports.WorkToolServerFactory, src ports.WorkSessionProfileSource, rt ports.WorkSessionRuntime) *WorkSessions {
	t.Helper()
	m, err := NewWorkSessions(WorkSessionsConfig{
		Runtime: rt, Launcher: launcher, Link: nilLink{}, Root: t.TempDir(), OwnLogin: true, InputTimeout: time.Minute, QuestionGrace: time.Second,
		Env:        []string{"PATH=/bin"},
		Principals: []ports.PrincipalInfo{{ID: "laptop", AuthMode: "cli_login", Executors: []string{"codex", "claude"}}},
		WorkTools:  tools, ToolLink: stubToolLink{}, Profiles: src,
	}, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	return m
}

// profileStartArgs is a start of a session that records ref.
func profileStartArgs(executor, profile string, ref *orch.WorkerProfileRef) ws1.StartArgs {
	args := ws1.StartArgs{SessionID: "7b0c1d2e-3f40-4a5b-8c6d-7e8f9a0b1c2d", Key: "a1b2c3d4e5f6a7b8", Executor: executor, Task: "task", Profile: profile}
	if ref != nil {
		args.WorkerProfile = &workerprofilev1.Ref{ID: ref.ID, Version: ref.Version, Digest: ref.Digest}
	}
	return args
}

// TestWorkerSessionInstallsItsRoutesBeforeTheCLIStarts: a profile start opens the listener in the session's mode, installs the
// server routes with their resolved headers before the runtime starts, and launches with the profile's launch part. The secret
// value stays with the listener and out of the launch and the spec.
func TestWorkerSessionInstallsItsRoutesBeforeTheCLIStarts(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		profile string
		routes  []string
	}{{orch.WorkProfileWrite, []string{"docs", "tracker"}}, {orch.WorkProfileRead, []string{"docs"}}} {
		log := &eventLog{}
		ref, snap := testWorkerProfile(t, testWorkerDoc())
		tools := &workerTools{log: log}
		launcher := &profileLauncher{log: log, settings: []byte(`{"permissions":{"allow":[]}}`)}
		rt := &orderedRuntime{log: log}
		m := newProfileSessions(t, launcher, tools, &profileSource{profile: snap}, rt)
		if reason := m.start(t.Context(), "laptop", profileStartArgs("codex", tc.profile, &ref)); reason != "" {
			t.Fatalf("%s: start refused: %s", tc.profile, reason)
		}
		if !slices.Equal(tools.modes, []string{tc.profile}) {
			t.Fatalf("%s: listener modes = %v", tc.profile, tools.modes)
		}
		if got := log.all(); !slices.Equal(got, []string{"install", "start"}) {
			t.Fatalf("%s: order = %v, want the routes installed before the start", tc.profile, got)
		}
		installed := tools.routes[0].installs[0]
		var names []string
		for _, s := range installed {
			names = append(names, s.Name)
		}
		if !slices.Equal(names, tc.routes) {
			t.Fatalf("%s: installed routes = %v, want %v", tc.profile, names, tc.routes)
		}
		if installed[0].Name == "docs" && installed[0].Headers["Authorization"] != wpSecret {
			t.Fatalf("%s: the listener does not hold the resolved header of its server", tc.profile)
		}
		if got := launcher.calls[0].launch; got.Mode != tc.profile || got.Instructions != "Use the tracker." || len(got.Servers) != len(tc.routes) {
			t.Fatalf("%s: launch part = %+v", tc.profile, got)
		}
		if string(rt.spec.ProfileSettings) != `{"permissions":{"allow":[]}}` {
			t.Fatalf("%s: spec settings = %q", tc.profile, rt.spec.ProfileSettings)
		}
		// The secret is in the listener only: the launch, the argv and the environment never carry it.
		launched := strings.Join(append(slices.Clone(rt.spec.Argv), rt.spec.Env...), "\n") + string(rt.spec.ProfileSettings)
		if strings.Contains(launched, wpSecret) || strings.Contains(launched, "Authorization") {
			t.Fatalf("%s: the launch carries a secret or a header name: %s", tc.profile, launched)
		}
	}
}

// TestWorkerSessionRefusesWhenItsProfileOrRoutesCannotRun: every failure of the profile path refuses the start with its safe
// reason, starts nothing, and leaves no listener behind.
func TestWorkerSessionRefusesWhenItsProfileOrRoutesCannotRun(t *testing.T) {
	t.Parallel()
	doc := testWorkerDoc()
	ref, snap := testWorkerProfile(t, doc)
	tampered := snap
	tampered.Document = testWorkerDoc()
	tampered.Document.Instructions = "Something else."
	missing := snap
	missing.Secrets = nil
	for _, tc := range []struct {
		name     string
		src      ports.WorkSessionProfileSource
		tools    *workerTools
		launcher ports.InteractiveLauncher
		reason   string
		started  bool
	}{
		{name: "no profile source", tools: &workerTools{log: &eventLog{}}, launcher: &profileLauncher{}, reason: reasonWorkerProfileUnavailable},
		{name: "snapshot not fetched", src: &profileSource{err: errors.New("unavailable")}, tools: &workerTools{log: &eventLog{}}, launcher: &profileLauncher{}, reason: reasonWorkerProfileUnavailable},
		{name: "document does not match its digest", src: &profileSource{profile: tampered}, tools: &workerTools{log: &eventLog{}}, launcher: &profileLauncher{}, reason: reasonWorkerProfileUnavailable},
		{name: "secret value missing", src: &profileSource{profile: missing}, tools: &workerTools{log: &eventLog{}}, launcher: &profileLauncher{}, reason: reasonWorkerProfileUnavailable},
		{name: "listener cannot start", src: &profileSource{profile: snap}, tools: &workerTools{log: &eventLog{}, startErr: errors.New("bind")}, launcher: &profileLauncher{}, reason: reasonExternalToolsUnavailable},
		{name: "routes refused", src: &profileSource{profile: snap}, tools: &workerTools{log: &eventLog{}, installErr: errors.New("refused")}, launcher: &profileLauncher{}, reason: reasonExternalToolsUnavailable},
		{name: "launcher without profile support", src: &profileSource{profile: snap}, tools: &workerTools{log: &eventLog{}}, launcher: codexLauncher{}, reason: reasonWorkerProfileUnavailable},
		{name: "launch refused", src: &profileSource{profile: snap}, tools: &workerTools{log: &eventLog{}}, launcher: &profileLauncher{err: errors.New("refused")}, reason: reasonWorkerProfileUnavailable},
	} {
		rt := &orderedRuntime{log: &eventLog{}}
		m := newProfileSessions(t, tc.launcher, tc.tools, tc.src, rt)
		if reason := m.start(t.Context(), "laptop", profileStartArgs("codex", orch.WorkProfileWrite, &ref)); reason != tc.reason {
			t.Fatalf("%s: reason = %q, want %q", tc.name, reason, tc.reason)
		}
		if rt.spec.Key != "" {
			t.Fatalf("%s: a refused start reached the runtime", tc.name)
		}
		for _, s := range tc.tools.routes {
			if s.closed == 0 {
				t.Fatalf("%s: a listener of a refused start stayed open", tc.name)
			}
		}
		if len(m.tools) != 0 {
			t.Fatalf("%s: a refused start left a transport behind: %d", tc.name, len(m.tools))
		}
	}
}

// TestWorkerSessionEmptySnapshotRunsAsItDidBeforeProfiles: a session whose snapshot is the empty document, or that records no
// profile at all, fetches nothing and takes the plain launch and the plain listener.
func TestWorkerSessionEmptySnapshotRunsAsItDidBeforeProfiles(t *testing.T) {
	t.Parallel()
	empty, err := orch.WorkerProfileDigest(orch.ResolvedWorkerProfile{})
	if err != nil {
		t.Fatal(err)
	}
	for _, ref := range []*orch.WorkerProfileRef{nil, {ID: "base", Version: 0, Digest: empty}} {
		src := &profileSource{}
		tools := &workerTools{log: &eventLog{}}
		launcher := &profileLauncher{}
		rt := &orderedRuntime{log: &eventLog{}}
		m := newProfileSessions(t, launcher, tools, src, rt)
		if reason := m.start(t.Context(), "laptop", profileStartArgs("codex", orch.WorkProfileRead, ref)); reason != "" {
			t.Fatalf("start refused: %s", reason)
		}
		if src.calls != 0 || len(launcher.calls) != 0 || len(tools.routes) != 0 || tools.plain != 1 {
			t.Fatalf("empty snapshot took the profile path: fetches=%d worker=%d routes=%d plain=%d", src.calls, len(launcher.calls), len(tools.routes), tools.plain)
		}
		if !slices.Equal(rt.spec.Argv, []string{"/usr/bin/codex", "--plain"}) {
			t.Fatalf("argv = %v, want the plain launch", rt.spec.Argv)
		}
	}
}

// TestWorkerSessionClaudeWritesItsMCPConfigBesideTheProduct: a Claude profile start writes the worker server entries on their
// host routes with the session token into the session home, and passes that file to the launch. The file never holds the secret.
func TestWorkerSessionClaudeWritesItsMCPConfigBesideTheProduct(t *testing.T) {
	t.Parallel()
	ref, snap := testWorkerProfile(t, testWorkerDoc())
	tools := &workerTools{log: &eventLog{}}
	launcher := &profileLauncher{}
	root := t.TempDir()
	m, err := NewWorkSessions(WorkSessionsConfig{
		Runtime: &orderedRuntime{log: &eventLog{}}, Launcher: launcher, Link: nilLink{}, Root: root, OwnLogin: true, InputTimeout: time.Minute, QuestionGrace: time.Second,
		Env:        []string{"PATH=/bin"},
		Principals: []ports.PrincipalInfo{{ID: "laptop", AuthMode: "cli_login", Executors: []string{"claude"}}},
		WorkTools:  tools, ToolLink: stubToolLink{}, Profiles: &profileSource{profile: snap},
	}, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	if reason := m.start(t.Context(), "laptop", profileStartArgs("claude", orch.WorkProfileWrite, &ref)); reason != "" {
		t.Fatalf("start refused: %s", reason)
	}
	home := filepath.Join(root, "sessions", "a1b2c3d4e5f6a7b8", "home")
	if got := launcher.calls[0].args.ProductMCPFile; got != filepath.Join(home, ".breans-work-mcp.json") {
		t.Fatalf("product config = %q", got)
	}
	// The worker servers' configuration is handed to the launch in memory and installed by the root launcher beside the
	// settings; nothing of it is written into the agent-writable session home (IMPL-059 B8d2c).
	if matches, _ := filepath.Glob(filepath.Join(home, "*worker*mcp*")); len(matches) != 0 {
		t.Fatalf("worker MCP configuration written into the session home: %v", matches)
	}
	raw := launcher.calls[0].mcp
	var file struct {
		MCPServers map[string]struct {
			Type    string            `json:"type"`
			URL     string            `json:"url"`
			Headers map[string]string `json:"headers"`
		} `json:"mcpServers"`
	}
	if err := json.Unmarshal(raw, &file); err != nil {
		t.Fatalf("worker config is not JSON: %v", err)
	}
	docs := file.MCPServers["docs"]
	if docs.Type != "http" || docs.URL != "http://127.0.0.1:4567/mcp/workers/docs" || docs.Headers["Authorization"] != "Bearer "+strings.Repeat("c", 64) {
		t.Fatalf("docs entry = %+v", docs)
	}
	if len(file.MCPServers) != 2 || strings.Contains(string(raw), wpSecret) {
		t.Fatalf("worker config holds %d servers or the secret: %s", len(file.MCPServers), raw)
	}
}

// TestWorkerSessionRefusalLeavesNoMCPConfigBehind: a Claude profile start that the launch refuses removes the worker
// configuration it wrote, so no token file of a refused start remains in the session home.
func TestWorkerSessionRefusalLeavesNoMCPConfigBehind(t *testing.T) {
	t.Parallel()
	ref, snap := testWorkerProfile(t, testWorkerDoc())
	launcher := &profileLauncher{err: errors.New("refused")}
	root := t.TempDir()
	m, err := NewWorkSessions(WorkSessionsConfig{
		Runtime: &orderedRuntime{log: &eventLog{}}, Launcher: launcher, Link: nilLink{}, Root: root, OwnLogin: true, InputTimeout: time.Minute, QuestionGrace: time.Second,
		Env:        []string{"PATH=/bin"},
		Principals: []ports.PrincipalInfo{{ID: "laptop", AuthMode: "cli_login", Executors: []string{"claude"}}},
		WorkTools:  &workerTools{log: &eventLog{}}, ToolLink: stubToolLink{}, Profiles: &profileSource{profile: snap},
	}, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	if reason := m.start(t.Context(), "laptop", profileStartArgs("claude", orch.WorkProfileWrite, &ref)); reason != reasonWorkerProfileUnavailable {
		t.Fatalf("reason = %q", reason)
	}
	if matches, _ := filepath.Glob(filepath.Join(root, "sessions", "a1b2c3d4e5f6a7b8", "home", "*worker*mcp*")); len(matches) != 0 {
		t.Fatalf("the refused start left MCP configuration behind: %v", matches)
	}
}

// stubToolLink is a product tool link that refuses every call; the profile tests never reach a tool call.
type stubToolLink struct{}

func (stubToolLink) ProductWorkTool(context.Context, ports.WorkToolQuery) (producttools.Result, error) {
	return producttools.Result{}, producttools.ErrDenied
}

// TestWorkerSessionLogsNeverCarryASecretValue: a snapshot whose secret value breaks the value rule is refused, and the value is in no
// line the host writes; the refusal itself is logged with its safe code.
func TestWorkerSessionLogsNeverCarryASecretValue(t *testing.T) {
	t.Parallel()
	ref, snap := testWorkerProfile(t, testWorkerDoc())
	snap.Secrets[0].Value = []byte("bad<" + wpSecret)
	var logs bytes.Buffer
	m, err := NewWorkSessions(WorkSessionsConfig{
		Runtime: &orderedRuntime{log: &eventLog{}}, Launcher: &profileLauncher{}, Link: nilLink{}, Root: t.TempDir(), OwnLogin: true, InputTimeout: time.Minute, QuestionGrace: time.Second,
		Env:        []string{"PATH=/bin"},
		Principals: []ports.PrincipalInfo{{ID: "laptop", AuthMode: "cli_login", Executors: []string{"codex"}}},
		WorkTools:  &workerTools{log: &eventLog{}}, ToolLink: stubToolLink{}, Profiles: &profileSource{profile: snap},
	}, slog.New(slog.NewTextHandler(&logs, nil)))
	if err != nil {
		t.Fatal(err)
	}
	if reason := m.start(t.Context(), "laptop", profileStartArgs("codex", orch.WorkProfileWrite, &ref)); reason != reasonWorkerProfileUnavailable {
		t.Fatalf("reason = %q", reason)
	}
	if strings.Contains(logs.String(), wpSecret) || !strings.Contains(logs.String(), "worker profile refused") {
		t.Fatalf("log lines = %q", logs.String())
	}
}
