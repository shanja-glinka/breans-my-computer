package hostclient_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/google/uuid"

	orch "github.com/shanja-glinka/agent-threads/services/main/internal/domain/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/hostv1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workerprofilev1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/hostclient"
)

// profileTransport records one call and answers it with reply, or with err when set.
type profileTransport struct {
	path, route string
	in          any
	reply       workerprofilev1.WorkSessionProfileResponse
	err         error
}

func (p *profileTransport) Post(_ context.Context, path, route string, in, out any) error {
	p.path, p.route, p.in = path, route, in
	if p.err != nil {
		return p.err
	}
	*out.(*workerprofilev1.WorkSessionProfileResponse) = p.reply
	return nil
}

// TestWorkSessionProfileRequestCarriesReferenceOnly checks what a host asks for: the route of its session, the host route class,
// and a body with the reference alone, never a secret value.
func TestWorkSessionProfileRequestCarriesReferenceOnly(t *testing.T) {
	t.Parallel()
	session := uuid.NewString()
	ref := orch.WorkerProfileRef{ID: "p1", Version: 3, Digest: "d3"}
	tr := &profileTransport{reply: workerprofilev1.WorkSessionProfileResponse{Ref: workerprofilev1.Ref{ID: "p1", Version: 3, Digest: "d3"}}}
	if _, err := hostclient.New(tr, "h-1").WorkSessionProfile(context.Background(), session, ref); err != nil {
		t.Fatal(err)
	}
	if tr.path != workerprofilev1.WorkSessionProfilePath("h-1", session) || tr.route != hostv1.RouteClass {
		t.Fatalf("call = %s route %s, want the session route under the host class", tr.path, tr.route)
	}
	raw, err := json.Marshal(tr.in)
	if err != nil {
		t.Fatal(err)
	}
	var body struct {
		Header wire.Header `json:"header"`
		Ref    struct {
			ID, Digest string
			Version    int64
		} `json:"ref"`
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		t.Fatal(err)
	}
	if body.Ref.ID != "p1" || body.Ref.Version != 3 || body.Ref.Digest != "d3" || strings.Contains(string(raw), "value") || strings.Contains(string(raw), "secret") {
		t.Fatalf("body = %s, want the reference alone", raw)
	}
}

// TestWorkSessionProfileMapsTheAnswer checks the mapping of the answer to the domain document and the secret values, and the
// refusal of an answer for another reference or a refused call.
func TestWorkSessionProfileMapsTheAnswer(t *testing.T) {
	t.Parallel()
	ref := orch.WorkerProfileRef{ID: "p1", Version: 3, Digest: "d3"}
	reply := workerprofilev1.WorkSessionProfileResponse{
		Ref: workerprofilev1.Ref{ID: "p1", Version: 3, Digest: "d3"},
		Document: workerprofilev1.Resolved{Instructions: "be brief", MCPServers: map[string]workerprofilev1.MCPServer{
			"docs": {Enabled: true, Transport: "http", URL: "https://mcp.example.test", Headers: map[string]workerprofilev1.SecretRef{"Authorization": {ID: "linear_key", Version: 2}}, Tools: []string{"search"}},
		}},
		Secrets: []workerprofilev1.SecretValue{{ID: "linear_key", Version: 2, Value: []byte("value-2")}},
	}
	t.Run("maps document and secrets", func(t *testing.T) {
		t.Parallel()
		tr := &profileTransport{reply: reply}
		out, err := hostclient.New(tr, "h-1").WorkSessionProfile(context.Background(), uuid.NewString(), ref)
		if err != nil {
			t.Fatal(err)
		}
		srv := out.Document.MCPServers["docs"]
		if out.Ref != ref || out.Document.Instructions != "be brief" || srv.URL != "https://mcp.example.test" || srv.Headers["Authorization"] != (orch.SecretRef{ID: "linear_key", Version: 2}) || len(srv.Tools) != 1 {
			t.Fatalf("answer = %+v, want the mapped document", out)
		}
		if len(out.Secrets) != 1 || out.Secrets[0].Secret != (orch.SecretRef{ID: "linear_key", Version: 2}) || string(out.Secrets[0].Value) != "value-2" {
			t.Fatalf("secrets = %+v, want linear_key v2 with its value", out.Secrets)
		}
	})
	t.Run("refuses an answer for another reference", func(t *testing.T) {
		t.Parallel()
		other := reply
		other.Ref.Digest = "other"
		tr := &profileTransport{reply: other}
		if _, err := hostclient.New(tr, "h-1").WorkSessionProfile(context.Background(), uuid.NewString(), ref); !errors.Is(err, hostclient.ErrWorkSessionProfileAnswer) {
			t.Fatalf("err = %v, want ErrWorkSessionProfileAnswer", err)
		}
	})
	t.Run("translates a not found refusal", func(t *testing.T) {
		t.Parallel()
		tr := &profileTransport{err: wire.NewError(wire.CodeNotFound, "")}
		if _, err := hostclient.New(tr, "h-1").WorkSessionProfile(context.Background(), uuid.NewString(), ref); !errors.Is(err, orch.ErrNotFound) {
			t.Fatalf("err = %v, want orch.ErrNotFound", err)
		}
	})
}
