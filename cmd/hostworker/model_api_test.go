package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/clisupport"
	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/models"
	"github.com/shanja-glinka/agent-threads/services/main/internal/platform/config"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/loopv1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/toolv1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/modelapi"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/hostworker"
)

// sdkBarrier grants each physical write of this host test and signs its matching completion.
type sdkBarrier struct{}

func (sdkBarrier) Write(_ context.Context, r loopv1.WriteRequest) (loopv1.WriteResponse, error) {
	if err := r.Validate(); err != nil {
		return loopv1.WriteResponse{}, err
	}
	out := loopv1.WriteResponse{Header: wire.V1(), WriteNo: r.WriteNo, Nonce: r.Nonce}
	switch {
	case r.Operation == loopv1.WriteBasisCheck:
		out.Verdict = loopv1.WriteCurrent
	case r.Outcome != "":
		out.Verdict, out.Outcome = loopv1.WriteRecorded, r.Outcome
	default:
		out.Verdict, out.TTLMs = loopv1.WriteAllowed, 1000
	}
	return out, nil
}

func (sdkBarrier) Read(context.Context, loopv1.ReadRequest) (toolv1.Response, error) {
	return toolv1.Response{}, errors.New("unexpected read")
}

func (sdkBarrier) Act(context.Context, loopv1.ActRequest) (loopv1.ActReceipt, error) {
	return loopv1.ActReceipt{}, errors.New("unexpected action")
}

func (sdkBarrier) ProviderKey(_ context.Context, id string, fence int64) (ports.ProviderKey, error) {
	if id != "second" || fence != 7 {
		return ports.ProviderKey{}, errors.New("refused")
	}
	return ports.ProviderKey{Provider: "deepseek", Secret: "sk-private-fixture"}, nil
}

type sdkHTTP func(*http.Request) (*http.Response, error)

func (f sdkHTTP) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func sdkClaim(t *testing.T, id string, own bool) ports.HostCommand {
	t.Helper()
	m := loopv1.Manifest{SystemPrompt: "respond only when necessary", Executor: "deepseek", Model: models.TestDeepSeekFlash, Effort: "high", BehaviorVersion: 1, BehaviorDigest: "sha256:behavior", Catalog: "catalogue-v1", ToolProfile: loopv1.ToolProfileText}
	for _, name := range loopv1.RequiredTools(m.ToolProfile) {
		m.Tools = append(m.Tools, loopv1.ManifestTool{Name: name, Description: name, SchemaVersion: "1", InputSchema: json.RawMessage(`{"type":"object"}`)})
	}
	var err error
	m.Digest, err = m.ComputeDigest()
	if err != nil {
		t.Fatal(err)
	}
	basis := &loopv1.Basis{}
	a := loopv1.InputArgs{
		StrictOrder: true, SessionKey: "s-" + id, ConversationID: "conv-" + id, AgentID: "agent", AgentName: "Test", Manifest: m, OwnKey: own,
		Input:     loopv1.Input{CommandID: "msg-" + id, Kind: loopv1.KindMessage, Seq: 1, Text: "text-of-" + id, Basis: basis},
		ExpiresAt: time.Now().Add(time.Minute), Basis: basis, HostCommandID: id, Fence: 7,
	}
	data, err := json.Marshal(a)
	if err != nil {
		t.Fatal(err)
	}
	return ports.HostCommand{ID: id, Kind: loopv1.CommandInputTools, PrincipalID: "host-deepseek", Args: data}
}

func TestProtectedSDKConcurrentSessions(t *testing.T) {
	for _, system := range []bool{false, true} {
		t.Run(map[bool]string{true: "platform", false: "personal"}[system], func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
			defer cancel()
			reqs := make(chan string, 4)
			release := make(chan struct{})
			rt := sdkHTTP(func(req *http.Request) (*http.Response, error) {
				b, err := io.ReadAll(req.Body)
				if err != nil {
					return nil, err
				}
				body := string(b)
				id := "first"
				if strings.Contains(body, "text-of-second") {
					id = "second"
				}
				want := "sk-host-fixture"
				if system && id == "second" {
					want = "sk-private-fixture"
				}
				if req.Header.Get("Authorization") != "Bearer "+want || strings.Contains(body, "sk-host-fixture") || strings.Contains(body, "sk-private-fixture") || strings.Contains(body, "text-of-denied") || strings.Contains(body, "text-of-first") != (id == "first") {
					t.Error("credential, history or owner mismatch")
				}
				reqs <- id
				select {
				case <-release:
				case <-ctx.Done():
					return nil, ctx.Err()
				}
				return &http.Response{Request: req, StatusCode: 200, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(`{"choices":[{"finish_reason":"stop","message":{"role":"assistant","content":""}}],"usage":{"prompt_tokens":12,"completion_tokens":4}}`))}, nil
			})
			ex := modelapi.New(modelapi.Config{Provider: "deepseek", APIKey: "sk-host-fixture", Principal: "host-deepseek", Transport: rt})
			var mu sync.Mutex
			last := map[string]loopv1.InputResult{}
			cfg := hostworker.AssistantLoopsConfig{Root: t.TempDir(), System: system, ServerPerSession: system, ProviderKeys: sdkBarrier{}, Link: sdkBarrier{}, Log: slog.New(slog.DiscardHandler), Report: func(_ context.Context, id string, u ports.HostCommandUpdate) error {
				var report loopv1.InputResult
				if err := json.Unmarshal(u.Result, &report); err != nil {
					return err
				}
				mu.Lock()
				last[id] = report
				mu.Unlock()
				return nil
			}}
			addAPIBackends(&cfg, map[string]ports.CLIExecutor{"deepseek": ex})
			loops := hostworker.NewAssistantLoops(cfg)
			if err := loops.Start(ctx); err != nil {
				t.Fatal(err)
			}
			defer func() { cancel(); _ = loops.Close() }()
			for _, id := range []string{"first", "second", "denied"} {
				loops.Handle(ctx, sdkClaim(t, id, id == "denied" || system && id == "second"), func(ports.HostCommandUpdate) { t.Errorf("immediate rejection for %s", id) })
			}
			status := func(id string) loopv1.InputResult { mu.Lock(); defer mu.Unlock(); return last[id] }
			wait := func() {
				first, second, denied := status("first"), status("second"), status("denied")
				t.Fatalf("unresolved protected route: %s %s / %s %s / %s %s", first.Status, first.Reason, second.Status, second.Reason, denied.Status, denied.Reason)
			}
			got := map[string]bool{}
			for len(got) != 2 {
				select {
				case id := <-reqs:
					got[id] = true
				case <-ctx.Done():
					wait()
				}
			}
			close(release)
			for status("first").Status != loopv1.StatusDone || status("second").Status != loopv1.StatusDone || status("denied").Status != loopv1.StatusUndelivered {
				select {
				case <-ctx.Done():
					wait()
				case <-time.After(10 * time.Millisecond):
				}
			}
			if len(reqs) != 0 || status("first").Usage == nil || status("first").Usage.InputTokens != 12 {
				t.Fatal("unexpected SDK call or missing usage")
			}
		})
	}
}

func TestPersonalProviderRegistrationKeepsTheProgramReport(t *testing.T) {
	t.Parallel()
	for _, scope := range []string{"gemini,deepseek", "codex,gemini,deepseek"} {
		t.Run(scope, func(t *testing.T) {
			cfg := config.HostWorkerConfig{HostID: "host", PersonalKeyRoot: t.TempDir(), PersonalExecutor: scope, DeepSeekAPIKey: "sk-service-not-personal"}
			copies := preparePersonalCLIs(t.Context(), &cfg, nil, "", slog.New(slog.DiscardHandler)).Book.snapshot()
			if !clisupport.ValidCopies(copies) || len(copies) != len(cfg.PersonalExecutors())-2 {
				t.Fatalf("invalid CLI copy count %d", len(copies))
			}
			executors := map[string]ports.CLIExecutor{}
			principals := addAPIExecutors(cfg, executors, func(root, name string) (string, error) {
				if root != cfg.PersonalKeyRoot {
					t.Fatal("wrong computer")
				}
				if name == "gemini" {
					return "AQ.synthetic-key-only-for-registration", nil
				}
				return "", nil
			})
			if len(principals) != 1 || principals[0].Provider != "gemini" || principals[0].AuthMode != "api_key" || principals[0].CredentialVersion == wire.RelayOnlyVersion {
				t.Fatal("unconfigured personal provider acquired a route")
			}
			for name, want := range map[string]string{"gemini": ports.LoginPresent, "deepseek": ports.LoginMissing} {
				caps, err := executors[name].Probe(t.Context())
				if err != nil || caps.Login != want || !clisupport.AppServer(name, caps.CLIVersion) {
					t.Errorf("provider %s did not advertise its real login and SDK", name)
				}
			}
		})
	}
}

func TestSharedSDKRegistrationSeparatesUnconfiguredRelay(t *testing.T) {
	t.Parallel()
	executors := map[string]ports.CLIExecutor{}
	cfg := config.HostWorkerConfig{HostID: "worker", DeepSeekAPIKey: "sk-service-fixture"}
	principals := addAPIExecutors(cfg, executors, nil)
	if len(principals) != 2 {
		t.Fatal("missing SDKs")
	}
	for _, p := range principals {
		if (p.CredentialVersion == wire.RelayOnlyVersion) != (p.Provider == "gemini") {
			t.Fatalf("wrong platform readiness of %s", p.Provider)
		}
	}
}
