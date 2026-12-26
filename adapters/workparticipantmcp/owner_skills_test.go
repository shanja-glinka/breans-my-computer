package workparticipantmcp

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
)

// skillText answers every call of owner_skills with one text and keeps the call.
type skillText struct {
	text string
	last ports.WorkOwnerSkillsCall
}

func (s *skillText) OwnerSkills(_ context.Context, call ports.WorkOwnerSkillsCall) ports.WorkParticipantResponse {
	s.last = call
	data, _ := json.Marshal(map[string]string{"text": s.text})
	return ports.WorkParticipantResponse{RequestID: call.RequestID, Status: "applied", Effect: "none", Data: data}
}

// TestOwnerSkillsAreServedByTheHostAlone checks that a call reaches the host and never the work core, that the largest text of a skill passes the
// bound of one answer even when every character of it is escaped, and that unknown arguments are refused.
func TestOwnerSkillsAreServedByTheHostAlone(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	core := func(context.Context, ports.WorkParticipantCall) (ports.WorkParticipantResponse, error) {
		t.Error("the call reached the work core")
		return ports.WorkParticipantResponse{}, errors.New("unexpected")
	}
	skills := &skillText{text: strings.Repeat("<", 32<<10)}
	server, err := (Factory{}).StartWithOptions(ctx, core, nil, ports.WorkToolOptions{OwnerSkills: skills})
	if err != nil {
		t.Fatal(err)
	}
	defer server.Close() //nolint:errcheck // test
	client := mcp.NewClient(&mcp.Implementation{Name: "work-test", Version: "1"}, nil)
	session, err := client.Connect(ctx, &mcp.StreamableClientTransport{Endpoint: server.Address(), HTTPClient: &http.Client{Transport: bearerTransport{server.Token()}}, DisableStandaloneSSE: true}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close() //nolint:errcheck // test
	result, response := callTool(t, session, "owner_skills", map[string]any{"request_id": "r1", "action": "read", "skill": "k"})
	var data struct{ Text string }
	if err := json.Unmarshal(response.Data, &data); err != nil || result.IsError || data.Text != skills.text || skills.last != (ports.WorkOwnerSkillsCall{RequestID: "r1", Action: "read", Skill: "k"}) {
		t.Fatalf("read: %s %q, %d bytes, call %+v, %v", response.Status, response.Code, len(data.Text), skills.last, err)
	}
	for _, bad := range []map[string]any{{"request_id": "r2", "action": "run"}, {"request_id": "r3", "action": "read", "path": "/etc"}, {"action": "list"}} {
		if result, response := callTool(t, session, "owner_skills", bad); !result.IsError || response.Code != "invalid_arguments" {
			t.Fatalf("%v: %+v", bad, response)
		}
	}
}
