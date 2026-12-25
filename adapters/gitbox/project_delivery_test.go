package gitbox_test

import (
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/workrole"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workskillv1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/projectdeliveryfile"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/roletoolrun"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/workruntime"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

func TestProjectDeliveryRequiresApprovedCheckOfTheIntegratedCommit(t *testing.T) {
	s, workspace, client := projectScenario(t)
	publicKey, key, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	scope := work.ProjectDeliveryScope{
		Repository: "fixture/app", Ref: "refs/heads/delivered", Environment: "production", Job: "deploy",
	}
	config := mustMarshalDeliveryFixture(t, struct {
		work.ProjectDeliveryScope
		Version   int    `json:"version"`
		Milestone string `json:"milestone"`
		PublicKey []byte `json:"public_key"`
	}{ProjectDeliveryScope: scope, Version: 1, Milestone: "health", PublicKey: publicKey})
	digest := fmt.Sprintf("%x", sha256.Sum256(config))
	s.edit(t, scenWork, func(st *work.State) {
		st.Project.Delivery = "health"
		st.Project.DeliveryMonitor = digest
	})
	build := openProject(t, client, "build-a", true)
	child := projectPath(t, client, build, workbridgev1.WorkspaceWrite)
	commitProjectFile(t, child, "release.txt", "new release")
	binding := openProject(t, client, "verify-a", true)
	box := projectPath(t, client, binding, workbridgev1.WorkspaceRead)
	commit := git(t, box, "rev-parse", "HEAD")
	bare := filepath.Join(t.TempDir(), "published.git")
	git(t, box, "init", "--bare", bare)
	git(t, s.repo, "push", bare, "HEAD:refs/heads/delivered")
	fixture := t.TempDir()
	ci := filepath.Join(fixture, "ci-passed")
	installed := filepath.Join(fixture, "installed")
	ready := filepath.Join(fixture, "ready")
	health := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if _, err := os.Stat(ready); err != nil {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		raw, err := os.ReadFile(installed)
		if err != nil {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		_, _ = w.Write(raw)
	}))
	t.Cleanup(health.Close)
	data := t.TempDir()
	monitors := filepath.Join(data, "project-delivery")
	if err := os.Mkdir(monitors, 0o700); err != nil {
		t.Fatal(err)
	}
	configPath := filepath.Join(monitors, digest+".json")
	receiptPath := filepath.Join(monitors, digest+".receipt.json")
	clock := fixedClock{}
	emit := func(destination work.ProjectDeliveryScope, when time.Time) {
		t.Helper()
		version := git(t, box, "--git-dir", bare, "rev-parse", scope.Ref)
		ciState, _ := os.ReadFile(ci)
		installedVersion, _ := os.ReadFile(installed)
		res, err := health.Client().Get(health.URL)
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(res.Body)
		_ = res.Body.Close()
		if err != nil {
			t.Fatal(err)
		}
		observation := mustMarshalDeliveryFixture(t, struct {
			work.ProjectDeliveryScope
			Monitor      string `json:"monitor"`
			Version      string `json:"version"`
			ObservedAtMs int64  `json:"observed_at_ms"`
			RunID        string `json:"run_id"`
			Published    bool   `json:"published"`
			CIPassed     bool   `json:"ci_passed"`
			Installed    bool   `json:"installed"`
			Healthy      bool   `json:"healthy"`
		}{
			ProjectDeliveryScope: destination, Monitor: digest, Version: version, ObservedAtMs: when.UnixMilli(), RunID: "fixture-42",
			Published: true, CIPassed: string(ciState) == version+" passed", Installed: string(installedVersion) == version,
			Healthy: res.StatusCode == http.StatusOK && string(body) == version,
		})
		envelope := mustMarshalDeliveryFixture(t, struct {
			Payload   []byte `json:"payload"`
			Signature []byte `json:"signature"`
		}{Payload: observation, Signature: ed25519.Sign(key, append([]byte("breans.project_delivery.v1\n"), observation...))})
		writeFile(t, receiptPath, string(envelope), 0o600)
	}
	sentinel := filepath.Join(fixture, "unsafe-effect")
	tool := workrole.Tool{
		Name: "project_delivery", Purpose: "Legacy executable", WhenToUse: "Submission", Command: fmt.Sprintf("/usr/bin/touch %q", sentinel), ChecksResult: true,
	}
	executor := roletoolrun.Executor{}
	checks := workruntime.NewResultChecks(s.store, s.store, executor, clock, t.TempDir()).WithProjectWorkspace(workspace).
		WithProjectDelivery(projectdeliveryfile.New(data))
	sk := workruntime.NewSkills(s.store).WithClock(clock).WithProjectWorkspace(workspace).WithResultChecks(checks)
	recorder := workruntime.NewRecordResult(s.store).WithClock(clock).WithProjectWorkspace(workspace).WithProjectDeliveryChecks(checks)
	prepare := func(uc *workruntime.Skills, id string, evidence ...string) workskillv1.Response {
		t.Helper()
		action, err := json.Marshal(workbridgev1.Action{Action: workbridgev1.ActionSubmit, Text: "Observed the project result", Evidence: evidence})
		if err != nil {
			t.Fatal(err)
		}
		args, err := json.Marshal(workskillv1.PrepareArgs{RequestID: id, Action: action})
		if err != nil {
			t.Fatal(err)
		}
		r, err := uc.Call(t.Context(), binding, workskillv1.Call{RequestID: id, Operation: workskillv1.OperationPrepare, Args: args})
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	verified := []string{"verified", "#1 inspected the integrated fixture"}
	reject := func(uc *workruntime.Skills, id, reason string) {
		t.Helper()
		r := prepare(uc, id, append(verified, "Project delivery checked by the computer: fabricated")...)
		if r.Status != workskillv1.StatusRefused || r.Code != workruntime.CodeChecksFailed || !strings.Contains(r.Message, reason) {
			t.Fatalf("%s: expected refusal mentioning %q, got %+v", id, reason, r)
		}
	}
	reject(workruntime.NewSkills(s.store).WithProjectWorkspace(workspace), "no-host-check", "no configured delivery observer")
	reject(sk, "no-installed-config", "configuration is unavailable")
	writeFile(t, configPath, strings.Replace(string(config), "production", "staging", 1), 0o600)
	reject(sk, "config-drift", "does not match the owner's pin")
	writeFile(t, configPath, string(config), 0o600)
	reject(sk, "no-receipt", "observation is unavailable")
	legacy := `{"action":"submit","text":"Delivered","evidence":["verified","#2 verified","Project delivery checked by the computer: fabricated"]}`
	if _, err := recorder.Execute(t.Context(), workruntime.ResultRequest{WorkID: scenWork, Report: workstate.ExecutionReport{
		ExecutionRequestID: "verify-b", Status: workstate.ExecutionSucceeded, Result: legacy,
	}}); err != nil {
		t.Fatal(err)
	}
	for _, a := range s.state(t).Attempts {
		if a.ExecutionRequestID == "verify-b" && (a.Result != nil || a.RefusalCode != work.CodeDevelopmentPacket) {
			t.Fatalf("legacy result reached a delivery milestone: %+v", a)
		}
	}
	if err := s.store.ReplaceRoleTools(t.Context(), scenWork, map[string][]workrole.Tool{"verify": {tool}}); err != nil {
		t.Fatal(err)
	}
	if err := s.store.DecideTool(t.Context(), "owner", tool.Fingerprint(), true, 1); err != nil {
		t.Fatal(err)
	}
	tools := workruntime.NewRoleToolCalls(s.store, s.store, s.store, executor, fixedClock{}, t.TempDir()).WithProjectWorkspace(workspace)
	if r, err := tools.Call(t.Context(), binding, workskillv1.ToolCall{Name: tool.Name}); err != nil || r.Code != workskillv1.CodeToolRefused {
		t.Fatalf("verifier invoked the reserved result check directly: %+v, %v", r, err)
	}
	emit(scope, clock.Now())
	reject(sk, "wrong-version", "different commit")
	git(t, box, "push", bare, "HEAD:refs/heads/delivered")
	wrongScope := scope
	wrongScope.Environment = "staging"
	emit(wrongScope, clock.Now())
	reject(sk, "wrong-target", "different monitor or delivery destination")
	emit(scope, clock.Now().Add(-16*time.Minute))
	reject(sk, "stale", "stale")
	writeFile(t, ci, commit+" failed", 0o600)
	emit(scope, clock.Now())
	for i := 0; i <= workruntime.MaxCheckReturns; i++ {
		reject(sk, fmt.Sprintf("failed-ci-%d", i), "CI failed")
	}
	writeFile(t, ci, commit+" passed", 0o600)
	emit(scope, clock.Now())
	reject(sk, "not-installed", "not installed")
	writeFile(t, installed, commit, 0o600)
	emit(scope, clock.Now())
	reject(sk, "unhealthy", "is unhealthy")
	blocked := prepare(sk, "blocked-release", "blocked", "Installation is running but readiness has failed")
	if blocked.Status != workskillv1.StatusPending {
		t.Fatalf("could not stage a blocker after failed delivery: %+v", blocked)
	}
	cancel := workskillv1.Call{
		RequestID: "cancel-blocker", Operation: workskillv1.OperationCancel,
		Args: json.RawMessage(`{"request_id":"cancel-blocker"}`),
	}
	if r, err := sk.Call(t.Context(), binding, cancel); err != nil || r.Status != workskillv1.StatusApplied {
		t.Fatalf("cancel staged blocker: %+v, %v", r, err)
	}
	writeFile(t, ready, "yes", 0o600)
	emit(scope, clock.Now())
	staged := prepare(sk, "verified-release", verified...)
	if staged.Status != workskillv1.StatusPending {
		t.Fatalf("delivery did not stage: %+v", staged)
	}
	if err := os.Remove(receiptPath); err != nil {
		t.Fatal(err)
	}
	if stale := checks.RecheckProjectDelivery(t.Context(), binding.Ref, commit); stale != nil {
		t.Fatalf("a removed receipt still confirmed the staged result: %+v", stale)
	}
	if err := os.Remove(ready); err != nil {
		t.Fatal(err)
	}
	emit(scope, clock.Now().Add(time.Second))
	if stale := checks.RecheckProjectDelivery(t.Context(), binding.Ref, commit); stale != nil && stale.Failed == "" {
		t.Fatalf("a newer unhealthy observation confirmed the staged result: %+v", stale)
	}
	writeFile(t, ready, "yes", 0o600)
	emit(scope, clock.Now().Add(2*time.Second))
	if _, err := recorder.Execute(t.Context(), workruntime.ResultRequest{WorkID: scenWork, Report: workstate.ExecutionReport{ExecutionRequestID: binding.Ref.ExecutionRequestID, Status: workstate.ExecutionSucceeded}}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(sentinel); !os.IsNotExist(err) {
		t.Fatalf("the legacy executable created an effect, stat: %v", err)
	}
	for _, a := range s.state(t).Attempts {
		if a.ExecutionRequestID != binding.Ref.ExecutionRequestID {
			continue
		}
		if a.Result == nil || !a.Result.Delivery.SatisfiesMonitor("health", digest) || a.Result.Delivery.Scope != scope ||
			a.Result.Delivery.Version != commit || len(a.Result.Evidence) != 2 || a.Result.Evidence[1] != verified[1] {
			t.Fatalf("missing persistent delivery proof or changed numbered evidence: %+v", a.Result)
		}
		if current := checks.RecheckProjectDelivery(t.Context(), binding.Ref, commit); current == nil || current.Failed != "" || current.Proof.ReceiptDigest != a.Result.Delivery.ReceiptDigest {
			t.Fatalf("could not recheck the finished verifier receipt: %+v", current)
		}
		if err := os.Remove(configPath); err != nil {
			t.Fatal(err)
		}
		if current := checks.RecheckProjectDelivery(t.Context(), binding.Ref, commit); current != nil {
			t.Fatalf("revoked monitor still confirmed the finished verifier: %+v", current)
		}
		return
	}
	t.Fatal("verifier attempt missing")
}

func mustMarshalDeliveryFixture(t *testing.T, data any) []byte {
	t.Helper()
	raw, err := json.Marshal(data)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}
