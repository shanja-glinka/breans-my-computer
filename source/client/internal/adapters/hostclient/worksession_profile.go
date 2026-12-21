package hostclient

import (
	"context"
	"errors"

	orch "github.com/shanja-glinka/agent-threads/services/main/internal/domain/orchestration"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/hostv1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workerprofilev1"
)

var _ ports.WorkSessionProfileSource = (*Client)(nil)

// ErrWorkSessionProfileAnswer means the Orchestrator answered a worker profile for another reference than the one asked for.
var ErrWorkSessionProfileAnswer = errors.New("worker profile answer does not match the request")

// WorkSessionProfile implements [ports.WorkSessionProfileSource]: the snapshot of one of this host's work sessions over its
// signed Orchestrator channel. The client keeps no copy; errors never contain a value.
func (c *Client) WorkSessionProfile(ctx context.Context, sessionID string, ref orch.WorkerProfileRef) (ports.WorkSessionProfile, error) {
	in := workerprofilev1.WorkSessionProfileRequest{Header: wire.V1(), Ref: workerprofilev1.Ref{ID: ref.ID, Version: ref.Version, Digest: ref.Digest}}
	var out workerprofilev1.WorkSessionProfileResponse
	if err := c.http.Post(ctx, workerprofilev1.WorkSessionProfilePath(c.hostID, sessionID), hostv1.RouteClass, in, &out); err != nil {
		return ports.WorkSessionProfile{}, workerProfileError(err)
	}
	got := orch.WorkerProfileRef{ID: out.Ref.ID, Version: out.Ref.Version, Digest: out.Ref.Digest}
	if got != ref {
		// An answer for another digest is a refusal of the snapshot itself, never a transient failure (IMPL-059 B8d3).
		return ports.WorkSessionProfile{}, errors.Join(ErrWorkSessionProfileAnswer, orch.NewWorkerProfileError(orch.WorkerProfileDigestMismatch))
	}
	secrets := make([]ports.WorkSessionProfileSecret, 0, len(out.Secrets))
	for _, s := range out.Secrets {
		secrets = append(secrets, ports.WorkSessionProfileSecret{Secret: orch.SecretRef{ID: s.ID, Version: s.Version}, Value: s.Value})
	}
	return ports.WorkSessionProfile{Ref: got, Document: resolvedFromWire(out.Document), Secrets: secrets}, nil
}

// workerProfileError maps the refusals of the Orchestrator for a snapshot to the domain codes a host classifies: a digest that
// does not match and a secret it does not hold. The wire error stays in the chain. Any other failure keeps its translation.
func workerProfileError(err error) error {
	switch wire.CodeOf(err) {
	case wire.CodeWorkerProfileDigestMismatch:
		return errors.Join(orch.NewWorkerProfileError(orch.WorkerProfileDigestMismatch), err)
	case wire.CodeWorkerProfileSecretMissing:
		return errors.Join(orch.NewWorkerProfileError(orch.WorkerProfileSecretMissing), err)
	case wire.CodeForbidden:
		// The Orchestrator refuses this session the snapshot: another read is refused the same way (IMPL-059 B8d3).
		return errors.Join(orch.ErrWorkSessionForbidden, err)
	}
	return translate(err)
}

// resolvedFromWire maps the wire document of a snapshot to the domain document.
func resolvedFromWire(d workerprofilev1.Resolved) orch.ResolvedWorkerProfile {
	doc := orch.ResolvedWorkerProfile{Instructions: d.Instructions, CLI: d.CLI}
	if d.MCPServers != nil {
		doc.MCPServers = make(map[string]orch.MCPServer, len(d.MCPServers))
		for name, s := range d.MCPServers {
			doc.MCPServers[name] = mcpServerFromWire(s)
		}
	}
	return doc
}

// mcpServerFromWire maps one wire MCP server of a snapshot to the domain server.
func mcpServerFromWire(s workerprofilev1.MCPServer) orch.MCPServer {
	out := orch.MCPServer{Enabled: s.Enabled, Transport: s.Transport, URL: s.URL, Command: s.Command, Args: s.Args, Tools: s.Tools, ReadOnly: s.ReadOnly}
	if s.Headers != nil {
		out.Headers = make(map[string]orch.SecretRef, len(s.Headers))
		for header, ref := range s.Headers {
			out.Headers[header] = orch.SecretRef{ID: ref.ID, Version: ref.Version}
		}
	}
	return out
}
