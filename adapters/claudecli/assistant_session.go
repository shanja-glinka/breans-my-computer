package claudecli

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"

	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/platform/safefile"
)

// assistantProfilePattern names the personal deny profile file of one live assistant backend in its session root; each backend
// gets its own file, so the release of one never removes the profile another one runs with (review F1B-08).
const assistantProfilePattern = ".breans-assistant-profile-*.json"

// AssistantSessionCheck refuses a live assistant session of Claude Code while a managed settings source of this host may declare
// hooks, which the session profile cannot disable (D-92 item 8). The host calls it before every process start (review F1B-08).
func AssistantSessionCheck(ctx context.Context) error {
	return managedHooksRefusal(ctx, defaultManagedSettings())
}

// AssistantSessionArgs prepares the execution profile of a live assistant session of Claude Code (IMPL-083 phase 1b) in root, an
// absolute private directory of the host, and returns it as argv for every process of the session: the owner's user, project
// and local settings are not loaded (--setting-sources ""), and the profile file loaded with --settings disables every hook, as
// the personal deny profile of a chat turn does (D-92 item 8). The memory Claude Code keeps for the folder is off: the assistant
// remembers through Breans, where the owner sees and deletes it (D-157). No file is attached to its input ([noFiles]). A host whose managed settings may declare hooks is refused before
// anything is written. The release removes the file.
func AssistantSessionArgs(ctx context.Context, root string) (args []string, release func() error, err error) {
	if !filepath.IsAbs(root) {
		return nil, nil, errors.New("claude assistant session root must be absolute")
	}
	if err := AssistantSessionCheck(ctx); err != nil {
		return nil, nil, err
	}
	if err := os.MkdirAll(root, 0o700); err != nil {
		return nil, nil, err
	}
	f, err := os.CreateTemp(root, assistantProfilePattern)
	if err != nil {
		return nil, nil, err
	}
	path := f.Name()
	if err := f.Close(); err != nil {
		return nil, nil, errors.Join(err, os.Remove(path))
	}
	raw, err := json.Marshal(map[string]any{"disableAllHooks": true, "autoMemoryEnabled": false, "permissions": map[string]any{"deny": noFiles()}})
	if err != nil {
		return nil, nil, errors.Join(err, os.Remove(path))
	}
	if err := safefile.Write(path, raw, 0o600); err != nil {
		return nil, nil, errors.Join(err, os.Remove(path))
	}
	release = func() error {
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return nil
	}
	return []string{"--setting-sources", "", "--settings", path}, release, nil
}
