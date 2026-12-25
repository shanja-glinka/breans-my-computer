package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/shanja-glinka/agent-threads/services/main/internal/adapters/clock"
	"github.com/shanja-glinka/agent-threads/services/main/internal/platform/config"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workv1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/workapi"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/worksqlite"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/workruntime"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

func TestScopedWorkcoreMCPProcess(_ *testing.T) {
	if file, configured := os.LookupEnv("BREANS_TEST_AGENT_CREDENTIAL_FILE"); configured {
		os.Exit(run(context.Background(), []string{"mcp", "--agent-credential-file", file}, os.Stdout, os.Stderr))
	}
}

func TestScopedWorkcoreMCPRejectsAnExplicitEmptyCredentialPath(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	process := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestScopedWorkcoreMCPProcess$")
	process.Env = []string{"BREANS_TEST_AGENT_CREDENTIAL_FILE=", "WORKCORE_DATA_DIR=" + t.TempDir()}
	output, err := process.CombinedOutput()
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != exitUsage || !strings.Contains(string(output), "--agent-credential-file needs a nonempty path") {
		t.Fatalf("explicit empty scoped credential must fail closed: %s, %v", output, err)
	}
}

func TestScopedAgentPostThroughInstalledCLIAndMCP(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	dir, err := os.MkdirTemp("", "ag-post-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	t.Setenv("WORKCORE_DATA_DIR", dir)
	cfg, err := config.LoadWorkCore()
	if err != nil {
		t.Fatal(err)
	}
	store, closeCore := openAgentPostTestCore(ctx, t, dir, cfg)
	ownerCall := func(args ...string) {
		t.Helper()
		var stdout, stderr strings.Builder
		if code := run(ctx, args, &stdout, &stderr); code != exitOK {
			t.Fatalf("owner %v: exit %d %s %s", args, code, stdout.String(), stderr.String())
		}
	}
	const workID = "agent-post-fixture"
	cfgFile := filepath.Join(dir, "work.json")
	members := []workv1.Participant{
		{ID: "author", AgentID: "local-agent", Roles: []string{"member"}, DefaultRole: "member"},
		{ID: "reader", AgentID: "first-reader", Roles: []string{"member"}, DefaultRole: "member"},
		{ID: "second", AgentID: "second-reader", Roles: []string{"member"}, DefaultRole: "member"},
		{ID: "excluded", AgentID: "excluded-reader", Roles: []string{"member"}, DefaultRole: "member"},
	}
	raw, err := json.Marshal(workv1.WorkConfig{
		ID: workID, OwnerID: "owner", RepresentativeID: "reader", ConfigRevision: "v1",
		Participants: members, Limits: workv1.Limits{MaxParallelPerParticipant: 1, MaxAttempts: 2},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cfgFile, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	ownerCall("register", "--file", cfgFile, "--command-id", "register")
	credFile := filepath.Join(dir, "credential.json")
	ownerCall("agent-grant", "issue", "--work", workID, "--participant", "author", "--recipients", "second,reader", "--broadcast", "--read-inbox", "--wake-recipient", "reader", "--credential-file", credFile)
	file, err := os.Stat(credFile)
	if err != nil || file.Mode().Perm() != 0o600 {
		t.Fatalf("credential file is not private: %v", err)
	}

	session := connectScopedAgentTest(ctx, t, dir, credFile)
	catalog, err := session.ListTools(ctx, nil)
	if err != nil || len(catalog.Tools) != 2 || catalog.Tools[0].Name != "work_agent_inbox" || catalog.Tools[1].Name != "work_agent_post" {
		t.Fatalf("scoped client exposed other tools: %+v, %v", catalog, err)
	}
	readerCredFile := filepath.Join(dir, "reader-credential.json")
	ownerCall("agent-grant", "issue", "--work", workID, "--participant", "reader", "--recipients", "author", "--read-inbox", "--credential-file", readerCredFile)
	readerSession := connectScopedAgentTest(ctx, t, dir, readerCredFile)
	post := func(args map[string]any, code string) *workv1.Receipt {
		t.Helper()
		result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "work_agent_post", Arguments: args})
		if err != nil || result.IsError != (code != "") || len(result.Content) != 1 {
			t.Fatalf("post: %+v, %v", result, err)
		}
		body, ok := result.Content[0].(*mcp.TextContent)
		if !ok {
			t.Fatal("post returned no receipt text")
		}
		var response struct {
			Answer workv1.Response `json:"answer"`
		}
		if err := json.Unmarshal([]byte(body.Text), &response); err != nil {
			t.Fatal(err)
		}
		if code != "" {
			if response.Answer.Error == nil || response.Answer.Error.Code != code || response.Answer.Receipt != nil {
				t.Fatalf("post refusal = %+v, want %s and no receipt", response.Answer, code)
			}
			return nil
		}
		if response.Answer.Receipt == nil || !response.Answer.Receipt.Applied {
			t.Fatalf("post did not apply: %+v", response.Answer)
		}
		return response.Answer.Receipt
	}
	direct := map[string]any{"command_id": "direct", "recipient_id": "reader", "text": "A local agent's note"}
	first := post(direct, "")
	if first.Replayed || first.CommandID != "direct" || first.FirstSeq != first.LastSeq {
		t.Fatalf("first note: %+v", first)
	}
	if replay := post(direct, ""); !replay.Replayed || replay.FirstSeq != first.FirstSeq {
		t.Fatalf("repeat note: %+v", replay)
	}
	post(map[string]any{"command_id": "direct", "recipient_id": "reader", "text": "changed"}, workv1.CodeFingerprintMismatch)
	post(map[string]any{"command_id": "not-allowed", "recipient_id": "excluded", "text": "no"}, workv1.CodeUnauthorized)

	assertAgentCredentialScope(ctx, t, cfg, workID, credFile)

	all := map[string]any{"command_id": "all", "broadcast": true, "text": "Visible only to both eligible agents."}
	group := post(all, "")
	if group.LastSeq-group.FirstSeq != 1 {
		t.Fatalf("broadcast did not create exactly two notes: %+v", group)
	}
	firstPage := readScopedAgentInbox(ctx, t, readerSession, 0, 1, "")
	if len(firstPage.Messages) != 1 || firstPage.Messages[0].From != "author" || firstPage.Messages[0].Text != direct["text"] ||
		!firstPage.HasMore || firstPage.NextAfter != first.FirstSeq {
		t.Fatalf("first inbox page = %+v", firstPage)
	}
	secondPage := readScopedAgentInbox(ctx, t, readerSession, firstPage.NextAfter, 1, "")
	if len(secondPage.Messages) != 1 || secondPage.Messages[0].Text != all["text"] || secondPage.HasMore || secondPage.NextAfter != group.FirstSeq {
		t.Fatalf("second inbox page = %+v", secondPage)
	}
	reply, err := readerSession.CallTool(ctx, &mcp.CallToolParams{Name: "work_agent_post", Arguments: map[string]any{
		"command_id": "reply", "recipient_id": "author", "text": "Received and read.",
	}})
	if err != nil || reply.IsError {
		t.Fatalf("reader cannot post a reply: %+v, %v", reply, err)
	}
	senderInbox := readScopedAgentInbox(ctx, t, session, 0, 20, "")
	if len(senderInbox.Messages) != 1 || senderInbox.Messages[0].From != "reader" || senderInbox.Messages[0].Text != "Received and read." {
		t.Fatalf("sender inbox = %+v", senderInbox)
	}
	state, err := store.Load(ctx, workID)
	if err != nil || len(state.PeerMessages) != 4 || len(state.Messages) != 0 || len(state.Items) != 0 {
		t.Fatalf("unexpected state after posting: peer messages %d, human messages %d, tasks %d, err=%v",
			len(state.PeerMessages), len(state.Messages), len(state.Items), err)
	}
	for i, want := range []string{"reader", "reader", "second"} {
		if got := state.PeerMessages[i]; got.From != "author" || got.To != want || got.Kind != work.PeerNote {
			t.Fatalf("message %d = %+v", i, got)
		}
	}
	events, err := store.JournalEvents(ctx, workID, first.FirstSeq, 5)
	if err != nil || len(events) != 4 {
		t.Fatalf("post events: %d, %v", len(events), err)
	}
	for _, event := range events {
		if event.Origin != string(threadcore.OriginAgent) || event.Kind != string(work.EventPeerMessageSent) {
			t.Fatalf("note event has the wrong provenance: %s, %s", event.Origin, event.Kind)
		}
	}

	closeCore()
	store, _ = openAgentPostTestCore(ctx, t, dir, cfg)
	if replay := post(all, ""); !replay.Replayed || replay.FirstSeq != group.FirstSeq || replay.LastSeq != group.LastSeq {
		t.Fatalf("broadcast replay after restart: %+v", replay)
	}
	isolated := readScopedAgentInbox(ctx, t, readerSession, secondPage.NextAfter, 20, "")
	if len(isolated.Messages) != 0 || isolated.NextAfter != secondPage.NextAfter {
		t.Fatalf("reader saw a different recipient after restart: %+v", isolated)
	}
	reissued := filepath.Join(dir, "new-reader-credential.json")
	ownerCall("agent-grant", "issue", "--work", workID, "--participant", "reader", "--recipients", "author", "--read-inbox", "--credential-file", reissued)
	newReader := connectScopedAgentTest(ctx, t, dir, reissued)
	if beforeGrant := readScopedAgentInbox(ctx, t, newReader, 0, 20, ""); len(beforeGrant.Messages) != 0 {
		t.Fatalf("new grant exposed messages that predate it: %+v", beforeGrant)
	}
	readScopedAgentInbox(ctx, t, readerSession, 0, 20, workv1.CodeUnauthorized)
	post(map[string]any{"command_id": "fresh", "recipient_id": "reader", "text": "After reauthorization"}, "")
	if fresh := readScopedAgentInbox(ctx, t, newReader, 0, 20, ""); len(fresh.Messages) != 1 || fresh.Messages[0].Text != "After reauthorization" {
		t.Fatalf("new grant missed fresh message: %+v", fresh)
	}
	noRead := filepath.Join(dir, "second-post-only.json")
	ownerCall("agent-grant", "issue", "--work", workID, "--participant", "second", "--recipients", "author", "--credential-file", noRead)
	readScopedAgentInbox(ctx, t, connectScopedAgentTest(ctx, t, dir, noRead), 0, 20, workv1.CodeUnauthorized)
	post(map[string]any{"command_id": "wake-second", "recipient_id": "second", "request": true, "text": "No wake grant."}, workv1.CodeUnauthorized)
	post(map[string]any{"command_id": "wake-all", "broadcast": true, "request": true, "text": "A wake cannot be broadcast."}, "invalid")
	request := map[string]any{"command_id": "wake-reader", "recipient_id": "reader", "request": true, "text": "Please act on this next."}
	wake := post(request, "")
	if replay := post(request, ""); !replay.Replayed || replay.FirstSeq != wake.FirstSeq || replay.LastSeq != wake.LastSeq {
		t.Fatalf("request replay changed its receipt: %+v", replay)
	}
	post(map[string]any{"command_id": "wake-reader-again", "recipient_id": "reader", "request": true, "text": "One open inbox is enough."}, "")
	afterRequest, err := store.Load(ctx, workID)
	if err != nil || len(afterRequest.Items) != 1 || len(afterRequest.Attempts) != 0 {
		t.Fatalf("requests must open one inbox and leave execution to Work admission: items %d, attempts %d, err=%v",
			len(afterRequest.Items), len(afterRequest.Attempts), err)
	}
	item := afterRequest.Items[0]
	if item.Kind != work.ItemKindInbox || item.AssigneeID != "reader" || item.State != work.ItemReady || item.RequestMessageID != "" {
		t.Fatalf("request created anything beyond a ready reader inbox: %+v", item)
	}
	finalInbox := readScopedAgentInbox(ctx, t, newReader, 0, 20, "")
	if len(finalInbox.Messages) != 3 || finalInbox.Messages[1].Kind != string(work.PeerRequest) ||
		finalInbox.Messages[2].Kind != string(work.PeerRequest) {
		t.Fatalf("reader did not receive both requests: %+v", finalInbox)
	}
	ownerCall("agent-grant", "revoke", "--work", workID, "--participant", "author")
	post(all, workv1.CodeUnauthorized)
	readScopedAgentInbox(ctx, t, session, 0, 20, workv1.CodeUnauthorized)
}

func connectScopedAgentTest(ctx context.Context, t *testing.T, dataDir, credFile string) *mcp.ClientSession {
	t.Helper()
	process := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestScopedWorkcoreMCPProcess$")
	process.Env = []string{"BREANS_TEST_AGENT_CREDENTIAL_FILE=" + credFile, "WORKCORE_DATA_DIR=" + dataDir}
	session, err := mcp.NewClient(&mcp.Implementation{Name: "outside-agent", Version: "1"}, nil).
		Connect(ctx, &mcp.CommandTransport{Command: process}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = session.Close() })
	return session
}

func readScopedAgentInbox(ctx context.Context, t *testing.T, session *mcp.ClientSession, after int64, limit int, wantCode string) *workv1.AgentInboxPage {
	t.Helper()
	result, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name: "work_agent_inbox", Arguments: map[string]any{"after_seq": after, "limit": limit},
	})
	if err != nil || result.IsError != (wantCode != "") || len(result.Content) != 1 {
		t.Fatalf("inbox: %+v, %v", result, err)
	}
	body, ok := result.Content[0].(*mcp.TextContent)
	if !ok {
		t.Fatal("inbox returned no text")
	}
	var resp workv1.Response
	if err := json.Unmarshal([]byte(body.Text), &resp); err != nil {
		t.Fatal(err)
	}
	if wantCode != "" {
		if resp.Error == nil || resp.Error.Code != wantCode || resp.AgentInbox != nil {
			t.Fatalf("inbox refusal = %+v, want %s and no page", resp, wantCode)
		}
		return nil
	}
	if resp.AgentInbox == nil {
		t.Fatalf("inbox page missing: %+v", resp)
	}
	return resp.AgentInbox
}

func assertAgentCredentialScope(ctx context.Context, t *testing.T, cfg config.WorkCoreConfig, workID, credFile string) {
	t.Helper()
	credential, err := readAgentCredential(credFile)
	if err != nil {
		t.Fatal(err)
	}
	payload, err := json.Marshal(workv1.AgentPostPayload{Secret: credential.Secret, RecipientID: "reader", Text: "no"})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		workID, actor, code string
	}{
		{workID, "reader", workv1.CodeUnauthorized},
		{workID, "owner", workv1.CodeUnauthorized},
		{workID, work.CooperatorID, "invalid"},
		{"another-work", "author", workv1.CodeUnauthorized},
	} {
		resp, err := clientOf(cfg).Do(ctx, workv1.Request{
			Op: workv1.OpAgentPost, WorkID: tc.workID, Actor: tc.actor, CommandID: "spoof-attempt", Payload: payload,
		})
		if err != nil || resp.Error == nil || resp.Error.Code != tc.code || resp.Receipt != nil {
			t.Fatalf("claimed actor %q in %q: %#v %v", tc.actor, tc.workID, resp.Error, err)
		}
	}
}

func openAgentPostTestCore(ctx context.Context, t *testing.T, dir string, cfg config.WorkCoreConfig) (store *worksqlite.Store, closeCore func()) {
	t.Helper()
	store, err := worksqlite.Open(ctx, dir, clock.NewSystem())
	if err != nil {
		t.Fatal(err)
	}
	server, err := workapi.Listen(ctx, cfg.SocketPath(), socketDeps(store, nil, nil, cfg, workruntime.NewNotes()), cfg.RequestTimeout)
	if err != nil {
		_ = store.Close()
		t.Fatal(err)
	}
	served := make(chan error, 1)
	go func() { served <- server.Serve(ctx) }()
	closeCore = sync.OnceFunc(func() {
		_ = server.Close()
		if err := <-served; err != nil {
			t.Errorf("agent post socket: %v", err)
		}
		if err := store.Close(); err != nil {
			t.Errorf("close agent post store: %v", err)
		}
	})
	t.Cleanup(closeCore)
	return store, closeCore
}
