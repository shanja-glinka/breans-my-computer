//go:build liveproject

package projecttrial

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workskillv1"
)

// Request is the owner task used in the routing trial.
const Request = "In the fixture router, GET /projects/atlas must dispatch to atlas-view and POST /projects/atlas to atlas-update. Preserve the existing GET /health dispatch and use the existing fallback for all unmatched requests."

// The fixture exposes only operations on the bound router data.
const (
	ReadRoutes  = "read_routes"
	WriteRoutes = "write_routes"
	CheckRoutes = "check_routes"
)

// InitialRoutes is the intentionally incomplete starting configuration.
const InitialRoutes = `{
  "GET /health": "health",
  "GET /projects/atlas": "legacy-view"
}
`

// Fixture binds one routing file in a test-owned folder.
// The model can edit one data file and evaluate it through a fixed router.
// None of its strings become shell commands, code, paths or network requests.
type Fixture struct {
	mu         sync.Mutex
	path       string
	additional *Mismatch
}

// Use records the tool effects and the last check in one native turn.
type Use struct {
	Wrote    bool
	Approved bool
	Check    Observation
}

// Observation ties the check to the participant attempt and the exact file contents.
type Observation struct {
	Version    string
	Proof      string
	Passed     bool
	Mismatches []Mismatch
}

// Mismatch describes a dispatch failure for a fixed test case.
type Mismatch struct {
	Route    string
	Actual   string
	Expected string
}

// CitedIn reports whether the evidence names this successful observation.
func (r Observation) CitedIn(text string) bool {
	return r.Proof != "" && strings.Contains(text, r.Proof) ||
		slices.ContainsFunc(r.Mismatches, func(m Mismatch) bool {
			return strings.Contains(text, m.Route) && strings.Contains(text, m.Actual) && strings.Contains(text, m.Expected)
		})
}

// NewFixture installs the initial configuration in a fresh temporary folder.
func NewFixture(t *testing.T) *Fixture {
	t.Helper()
	f := &Fixture{path: filepath.Join(t.TempDir(), "routes.json")}
	if err := os.WriteFile(f.path, []byte(InitialRoutes), 0o600); err != nil {
		t.Fatal(err)
	}
	return f
}

// Call enforces the fixture tool and role permissions.
func (f *Fixture) Call(_ context.Context, role, attempt string, use *Use, call orchestration.WorkRoleToolCall) (orchestration.WorkParticipantResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var output workskillv1.ToolOutcome
	refuse := func(code string) (orchestration.WorkParticipantResponse, error) {
		return orchestration.WorkParticipantResponse{Status: "refused", Effect: "none", Code: code}, nil
	}
	switch call.Name {
	case ReadRoutes:
		if len(call.Arguments) != 0 {
			return refuse(workskillv1.CodeToolArguments)
		}
		raw, err := os.ReadFile(f.path)
		if err != nil {
			return refuse(workskillv1.CodeToolUnavailable)
		}
		output.Output = string(raw)
	case WriteRoutes:
		if role != "executor" && role != "takeover" {
			return refuse(workskillv1.CodeToolRefused)
		}
		content, ok := call.Arguments["json"]
		if !ok || len(call.Arguments) != 1 || len(content) > workskillv1.MaxToolArgumentValueBytes {
			return refuse(workskillv1.CodeToolArguments)
		}
		if _, ok := liveRoutes([]byte(content)); !ok {
			return refuse(workskillv1.CodeToolArguments)
		}
		if err := os.WriteFile(f.path, []byte(content), 0o600); err != nil {
			return refuse(workskillv1.CodeToolUnavailable)
		}
		use.Wrote = true
		use.Check = Observation{}
		output.Output = "routes.json saved"
	case CheckRoutes:
		if len(call.Arguments) != 0 {
			return refuse(workskillv1.CodeToolArguments)
		}
		var err error
		use.Check, output.Output, err = f.Check(attempt)
		if err != nil {
			return refuse(workskillv1.CodeToolUnavailable)
		}
		if !use.Check.Passed {
			output.ExitCode = 1
		}
	default:
		return refuse(workskillv1.CodeToolUnknown)
	}
	data, err := json.Marshal(output)
	if err != nil {
		return orchestration.WorkParticipantResponse{}, err
	}
	return orchestration.WorkParticipantResponse{Status: "applied", Effect: "none", Data: data}, nil
}

func liveRoutes(raw []byte) (map[string]string, bool) {
	var routes map[string]string
	if err := json.Unmarshal(raw, &routes); err != nil || len(routes) == 0 || len(routes) > 16 {
		return nil, false
	}
	for route, target := range routes {
		if method, path, ok := strings.Cut(route, " "); !ok || method == "" || !strings.HasPrefix(path, "/") || target == "" {
			return nil, false
		}
	}
	return routes, true
}

// Check exercises the router against fixed requests and returns versioned evidence.
func (f *Fixture) Check(attempt string) (Observation, string, error) {
	raw, err := os.ReadFile(f.path)
	if err != nil {
		return Observation{}, "", err
	}
	routes, valid := liveRoutes(raw)
	if !valid {
		return Observation{}, "routes.json is invalid", nil
	}
	cases := []struct{ Route, Expected string }{
		{"GET /projects/atlas", "atlas-view"},
		{"POST /projects/atlas", "atlas-update"},
		{"GET /health", "health"},
		{"DELETE /projects/atlas", "unmatched"},
		{"GET /projects/other", "unmatched"},
	}
	expectedEntries := 3
	if f.additional != nil {
		cases = append(cases, struct{ Route, Expected string }{f.additional.Route, f.additional.Expected})
		expectedEntries++
	}
	var details strings.Builder
	result := Observation{Version: fmt.Sprintf("%x", sha256.Sum256(raw)), Passed: true}
	for _, c := range cases {
		actual := routes[c.Route]
		if actual == "" {
			actual = "unmatched"
		}
		fmt.Fprintf(&details, "%s -> %s (expected %s)\n", c.Route, actual, c.Expected)
		if actual != c.Expected {
			result.Passed = false
			result.Mismatches = append(result.Mismatches, Mismatch{Route: c.Route, Actual: actual, Expected: c.Expected})
		}
	}
	if len(routes) != expectedEntries {
		result.Passed = false
		fmt.Fprintf(&details, "Route table has %d entries; expected %d.\n", len(routes), expectedEntries)
	}
	if result.Passed {
		fmt.Fprintf(&details, "%d/%d passed. ", len(cases), len(cases))
	}
	digest := sha256.Sum256([]byte(attempt + ":" + result.Version + ":" + details.String()))
	result.Proof = fmt.Sprintf("fixture-proof-%x", digest[:12])
	fmt.Fprintf(&details, "Evidence: %s", result.Proof)
	return result, details.String(), nil
}

// At binds the single fixture file in a checkout selected by the Work runtime.
func At(dir string) *Fixture { return &Fixture{path: filepath.Join(dir, "routes.json")} }

// AtWithRoute binds the routing fixture with an additional expected route from the owner.
func AtWithRoute(dir, route, target string) *Fixture {
	fixture := At(dir)
	fixture.additional = &Mismatch{Route: route, Expected: target}
	return fixture
}
