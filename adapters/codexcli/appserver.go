package codexcli

import (
	"errors"
	"path/filepath"

	"github.com/shanja-glinka/agent-threads/services/main/internal/platform/codexhistory"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
)

// appServerHomeName is the persistent private Codex home of the assistant app-server (IMPL-083 Assignment) in its session root.
const appServerHomeName = ".codex-loop"

// AppServerHome prepares the private Codex home of an assistant app-server under root, an absolute directory of the host: a
// kept home linked to the owner's File-store login named by env (CODEX_HOME, or HOME/.codex), as a task session's home is
// (IMPL-072 A1), with nothing else of the owner's home in it (no AGENTS.md, config or MCP servers). It returns the home, the
// paths the session's tools must never read, and a close that releases the open directory handles and keeps the tree.
func AppServerHome(root string, env []string) (home string, deny []string, closeHome func() error, err error) {
	private, err := prepareHome(root, env, appServerHomeName, true)
	if err != nil {
		if private != nil {
			err = errors.Join(err, private.close())
		}
		return "", nil, nil, err
	}
	return private.path, []string{private.path, private.sourceHome, private.sourceAlias}, private.close, nil
}

// AppServerThreads is the directory where the app-server of [AppServerHome] with the same root keeps the files of its threads.
func AppServerThreads(root string) string { return filepath.Join(root, appServerHomeName, "sessions") }

// AppServerSettings is the execution profile of an assistant app-server as -c settings (IMPL-083 Assignment): the same as a chat turn
// of an owner's computer without a role — no shell, no unified exec, no local image, no plugins, apps, browser or computer use,
// no multi-agent or skills of the owner, a filesystem profile that denies the root and the CLI's folders, no network for local
// tools — and prompts kept out of the login folder's shared history (D-87). deny are the folders the profile must refuse beside
// the CLI's own (the private home of [AppServerHome]); home is the session root.
func AppServerSettings(home string, deny []string) []string {
	t := ports.Turn{Home: home, ToolDenyPaths: deny}
	settings := []string{
		`project_doc_max_bytes=0`,
		`agents.enabled=false`,
		`features.multi_agent_v2=false`,
		`features.multi_agent=false`,
		`skills.include_instructions=false`,
		`features.plugins=false`,
		`features.recommended_plugins=false`,
		`features.apps=false`,
		`features.browser_use=false`,
		`features.browser_use_external=false`,
		`features.computer_use=false`,
	}
	settings = append(settings, profileSettings(t)...)
	return append(settings, `cli_auth_credentials_store="file"`, codexhistory.Setting)
}
