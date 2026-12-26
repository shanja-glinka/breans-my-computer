package workparticipantmcp

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
)

const (
	// prepareDigestBeforeTheJournal and prepareDigestBeforeTheJournalFiles pin the plain schemas without the owner fields of D-230.
	prepareDigestBeforeTheJournal      = "109d103ce2b536922846f2b6c76285fca51aa5fa06d155847677960e375dd196"
	prepareDigestBeforeTheJournalFiles = "614d834f9fccf48fb03817081cfc11924bdad87770201f14cde10131e766e538"
)

func digestOf(t *testing.T, schema map[string]any) string {
	t.Helper()
	raw, err := json.Marshal(schema)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

// TestThePrepareToolOfAnOlderSchemaIsTheOneOfBeforeTheJournal checks that the owner fields extend the older schemas and that the journal is opt-in.
func TestThePrepareToolOfAnOlderSchemaIsTheOneOfBeforeTheJournal(t *testing.T) {
	for name, tc := range map[string]struct {
		schema map[string]any
		want   string
	}{
		"plain":              {prepareSchema(), prepareDigestBeforeTheJournal},
		"plain, by the form": {prepareSchemaFor(false, false), prepareDigestBeforeTheJournal},
		"files":              {prepareSchemaWith(true), prepareDigestBeforeTheJournalFiles},
		"files, by the form": {prepareSchemaFor(true, false), prepareDigestBeforeTheJournalFiles},
	} {
		properties := tc.schema["properties"].(map[string]any)["action"].(map[string]any)["properties"].(map[string]any)
		if properties["understanding"] == nil || properties["audience"] == nil {
			t.Errorf("%s: the schema lacks the owner fields", name)
		}
		delete(properties, "understanding")
		delete(properties, "audience")
		if got := digestOf(t, tc.schema); got != tc.want {
			t.Errorf("%s: the digest of the schema is %s, it was %s before the journal", name, got, tc.want)
		}
	}
	for _, files := range []bool{false, true} {
		with, without := prepareSchemaFor(files, true), prepareSchemaFor(files, false)
		if digestOf(t, with) == digestOf(t, without) {
			t.Fatalf("files %v: the journal changed nothing", files)
		}
		enum := with["properties"].(map[string]any)["action"].(map[string]any)["properties"].(map[string]any)["action"].(map[string]any)["enum"].([]string)
		old := without["properties"].(map[string]any)["action"].(map[string]any)["properties"].(map[string]any)["action"].(map[string]any)["enum"].([]string)
		if !slices.Contains(enum, "note_decision") || !slices.Contains(enum, "revise_decisions") || slices.Contains(old, "note_decision") || slices.Contains(old, "revise_decisions") {
			t.Fatalf("files %v: the actions of the journal are in %v and in %v", files, enum, old)
		}
	}
	journal, plain := prepareSchemaFor(false, true), prepareSchemaFor(false, false)
	for raw, want := range map[string][2]bool{
		`{"request_id":"r1","action":{"action":"note_decision","text":"No libraries.","source":"m-1"}}`:                                   {true, false},
		`{"request_id":"r1","action":{"action":"revise_decisions","remove":["d1"],"add":[{"text":"Reports in Russian.","source":null}]}}`: {true, false},
		`{"request_id":"r1","action":{"action":"release_box"}}`:                                                                           {true, true},
	} {
		if got := validSchemaArguments([]byte(raw), journal); got != want[0] {
			t.Errorf("the journal schema takes %s: %v", raw, got)
		}
		if got := validSchemaArguments([]byte(raw), plain); got != want[1] {
			t.Errorf("the schema of before the journal takes %s: %v", raw, got)
		}
	}
}

// TestTheCatalogOfAnAttemptOffersTheJournalOnlyWhenAsked: the listed work_prepare of a started catalog names the actions of the journal and their fields for
// StartWithOptions with Decisions, and for every other start it names none of them and is the same text as the plain start lists.
func TestTheCatalogOfAnAttemptOffersTheJournalOnlyWhenAsked(t *testing.T) {
	t.Parallel()
	callback := func(context.Context, ports.WorkParticipantCall) (ports.WorkParticipantResponse, error) {
		return ports.WorkParticipantResponse{Status: "pending", Effect: "none"}, nil
	}
	listPrepare := func(t *testing.T, start func(context.Context) (ports.WorkParticipantToolSession, error)) (schema, description string) {
		t.Helper()
		ctx, cancel := context.WithCancel(t.Context())
		server, err := start(ctx)
		if err != nil {
			cancel()
			t.Fatal(err)
		}
		t.Cleanup(func() { cancel(); _ = server.Close() })
		client := mcp.NewClient(&mcp.Implementation{Name: "work-test", Version: "1"}, nil)
		session, err := client.Connect(ctx, &mcp.StreamableClientTransport{Endpoint: server.Address(), HTTPClient: &http.Client{Transport: bearerTransport{server.Token()}}, DisableStandaloneSSE: true}, nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = session.Close() })
		listed, err := session.ListTools(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		for _, tool := range listed.Tools {
			if tool.Name == "work_prepare" {
				raw, err := json.Marshal(tool.InputSchema)
				if err != nil {
					t.Fatal(err)
				}
				return string(raw), tool.Description
			}
		}
		t.Fatal("no work_prepare in the catalog")
		return "", ""
	}
	options := func(o ports.WorkToolOptions) func(context.Context) (ports.WorkParticipantToolSession, error) {
		return func(ctx context.Context) (ports.WorkParticipantToolSession, error) {
			return (Factory{}).StartWithOptions(ctx, callback, nil, o)
		}
	}
	plainSchema, plainDescription := listPrepare(t, func(ctx context.Context) (ports.WorkParticipantToolSession, error) {
		return (Factory{}).Start(ctx, callback)
	})
	filesSchema, _ := listPrepare(t, func(ctx context.Context) (ports.WorkParticipantToolSession, error) {
		return (Factory{}).StartWithFiles(ctx, callback, nil)
	})
	names := []string{"note_decision", "revise_decisions", "\"remove\"", "\"add\""}
	for _, name := range names {
		if strings.Contains(plainSchema, name) || strings.Contains(filesSchema, name) {
			t.Fatalf("the plain catalog offers %s", name)
		}
	}
	for name, tc := range map[string]struct {
		opts ports.WorkToolOptions
		want string
	}{
		"options without the journal":        {ports.WorkToolOptions{}, plainSchema},
		"options with the files, no journal": {ports.WorkToolOptions{Files: true}, filesSchema},
	} {
		got, description := listPrepare(t, options(tc.opts))
		if got != tc.want || description != plainDescription {
			t.Errorf("%s: the catalog differs from the plain one", name)
		}
	}
	for name, opts := range map[string]ports.WorkToolOptions{"the journal": {Decisions: true}, "the journal and the files": {Files: true, Decisions: true}} {
		got, description := listPrepare(t, options(opts))
		for _, want := range names {
			if !strings.Contains(got, want) {
				t.Errorf("%s: the catalog has no %s", name, want)
			}
		}
		if description != plainDescription {
			t.Errorf("%s: the description of the tool changed", name)
		}
	}
}
