package main

import (
	"encoding/json"
	"flag"
	"io"
	"os"
	"path/filepath"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workv1"
)

// Describe the owner's request without opening the credential file, issuing a
// grant or claiming the core will accept it. Only issue checks live authority.
func previewAgentGrant(w *workv1.WorkConfig, participant, file string, fs *flag.FlagSet, stdout, stderr io.Writer) int {
	path, err := filepath.Abs(file)
	if err != nil {
		say(stderr, "workcore agent-grant: could not resolve the credential path\n")
		return exitUsage
	}
	if _, err := os.Lstat(path); !os.IsNotExist(err) { //nolint:gosec // Check only whether the owner's CLI destination exists, including dangling links.
		say(stderr, "workcore agent-grant: choose an unused path for the new credential\n")
		return exitUsage
	}
	var agentID string
	for _, p := range w.Participants {
		if p.ID == participant && p.ID != w.OwnerID {
			agentID = p.AgentID
		}
	}
	if agentID == "" {
		say(stderr, "workcore agent-grant: choose a registered agent participant in this Work\n")
		return exitUsage
	}

	// Use the very same parsed options and descriptions as issue. Keep command
	// arguments separate so that names and paths never become shell syntax.
	type option struct {
		Name  string `json:"name"`
		Value string `json:"value"`
		Use   string `json:"use"`
	}
	requested := []option{}
	fs.Visit(func(f *flag.Flag) {
		switch f.Name {
		case "data", "work", "participant", "credential-file":
		default:
			requested = append(requested, option{f.Name, f.Value.String(), f.Usage})
		}
	})
	preview := map[string]any{
		"status": "preview", "work_id": w.ID, "local_only": w.LocalOnly, "config_revision": w.ConfigRevision,
		"participant_id": participant, "agent_id": agentID, "requested": requested,
		"notice":               "No access issued. Review again if membership changes. After approval, issue checks these options and replaces any current grant for this participant. If granted, inbox access starts at issue. A Work credential grants no Breans account access. Keep the private file on this computer.",
		"mcp_args_after_issue": []string{"workcore", "mcp", "--agent-credential-file", path},
		"revoke_args":          []string{"workcore", "agent-grant", "revoke", "--work", w.ID, "--participant", participant},
	}
	if err := json.NewEncoder(stdout).Encode(preview); err != nil {
		say(stderr, "workcore agent-grant: could not write the preview\n")
		return exitFailure
	}
	return exitOK
}
