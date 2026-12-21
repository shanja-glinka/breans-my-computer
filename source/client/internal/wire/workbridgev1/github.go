package workbridgev1

import (
	"bytes"
	"encoding/json"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/githubv1"
)

const (
	// GitHubToolName names the read-only connector tool used in the two Work lanes.
	GitHubToolName = "github_read"
	// MaxGitHubToolOutputBytes bounds the untrusted text passed to a Work assistant.
	MaxGitHubToolOutputBytes = 32 << 10
	// HostGitHubReadPathFormat receives a GitHub read from the signed local Work core.
	HostGitHubReadPathFormat = wire.MachinePathPrefix + "hosts/%s/work:github-read"
	// GitHubReadPath receives that read from Orchestrator on Core's private listener.
	GitHubReadPath = wire.MachinePathPrefix + "work:github-read"
)

// DecodeGitHubSelection decodes the assistant's strict, credential-free arguments.
func DecodeGitHubSelection(raw []byte) (githubv1.Selection, bool) {
	var s githubv1.Selection
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if !json.Valid(raw) || dec.Decode(&s) != nil || !s.Valid() {
		return githubv1.Selection{}, false
	}
	return s, true
}

// GitHubToolOutput is the transient data returned by a local representative's read.
type GitHubToolOutput struct {
	Text      string `json:"text"`
	Truncated bool   `json:"truncated,omitempty"`
}

// GitHubReadBody binds a selection to the Work configuration of the admitted local attempt.
type GitHubReadBody struct {
	WorkID         string             `json:"workId"`
	ConfigRevision string             `json:"configRevision"`
	Selection      githubv1.Selection `json:"selection"`
}

// Valid checks the read scope and selection before either bridge hop uses them.
func (b *GitHubReadBody) Valid() bool {
	return b.WorkID != "" && len(b.WorkID) <= MaxIDBytes &&
		b.ConfigRevision != "" && len(b.ConfigRevision) <= MaxRevisionBytes && b.Selection.Valid()
}

// HostGitHubReadRequest carries only the read body under the machine signature of the computer.
type HostGitHubReadRequest struct {
	wire.Header
	GitHubReadBody
}

// GitHubReadRequest carries Orchestrator's derived authority and the read body to Core.
type GitHubReadRequest struct {
	wire.Header
	Authority Authority      `json:"authority"`
	Body      GitHubReadBody `json:"body"`
}
