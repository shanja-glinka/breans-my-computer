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

// The digests of the JSON of work_prepare as it was before the journal of decisions (IMPL-071, D-147), without and with the files. An attempt of the schema v1,
// v2, coop1 or coop2 is offered the tool byte for byte as it was.
const (
	// The digests moved once, when the optional "sheet" of an ask (D-183) joined the properties of an action, as the optional "options" of
	// D-131 had before them: an old Core reads a question without the field and shows no window, so the field needs no announcement.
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

// TestThePrepareToolOfAnOlderSchemaIsTheOneOfBeforeTheJournal: without the journal the schema of work_prepare is byte for byte the one of before it, and with the
// files too; the journal adds its two actions and its fields to a schema that asks for it.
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
