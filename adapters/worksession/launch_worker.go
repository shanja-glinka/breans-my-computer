package worksession

import (
	"encoding/json"
	"maps"
	"path/filepath"
	"slices"
	"strconv"

	orch "github.com/shanja-glinka/agent-threads/services/main/internal/domain/orchestration"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	ws1 "github.com/shanja-glinka/agent-threads/services/main/internal/wire/worksessionv1"
)

// workerTokenVariable is the environment variable that carries the session token to Codex, as the product catalogue
// does: the CLI sends it as the bearer of every host route of the session, and the host proxy checks it.
const workerTokenVariable = "BREANS_TOOL_TOKEN" //nolint:gosec // an environment variable name, not a credential

// workerToolTimeoutSeconds bounds one call of a worker server's tool, as the product catalogue does.
const workerToolTimeoutSeconds = 30

// workerSpec is the worker profile part of one launch (IMPL-059 B8d2b): the launch part of the resolved document.
type workerSpec struct {
	launch orch.WorkerLaunch
}

// LaunchWorker builds the launch of a session of a worker profile (IMPL-059 B8d2b). It is [Launcher.Launch] for an
// isolated real CLI with the profile's launch part: the whitelisted keys and the HTTP servers join the arguments of
// the CLI, the instructions follow the product instructions, and a Claude launch names the settings file and the MCP
// file that the root launcher installs (ports.InteractiveLaunch.ProfileSettings and ProfileMCP) and never carries them
// in argv. The MCP file holds the product declaration and the servers of the profile, built from the session's listener
// (IMPL-059 D18). A fake, unverified or unisolated launcher refuses a profile: a profile runs only on a shared host's
// isolation. A Codex launch is refused with [ErrCodexConfigLayer] when a Codex configuration layer of its work folder names
// an MCP server outside the profile and the product's own, because Codex would merge that server into the launch (IMPL-059
// B8 audit Assignment).
func (l Launcher) LaunchWorker(args ws1.StartArgs, dir, home, journal string, w orch.WorkerLaunch) (ports.InteractiveLaunch, error) {
	if l.Fake || !l.Real {
		return ports.InteractiveLaunch{}, ErrUnverified
	}
	if !l.Isolated {
		return ports.InteractiveLaunch{}, ports.ErrIsolationRequired
	}
	if w.Empty() {
		return ports.InteractiveLaunch{}, ErrInvalid
	}
	if args.Executor == "codex" {
		system := l.CodexSystemFolder
		if system == "" {
			system = codexSystemFolder
		}
		if err := checkCodexConfig(dir, system); err != nil {
			return ports.InteractiveLaunch{}, err
		}
	}
	return l.launch(args, dir, home, journal, &workerSpec{launch: w})
}

// check refuses a worker launch that the product paths cannot carry safely: a mode other than the session's, a session
// without the product listener (its routes live there), an instruction text beyond the product bound, and a home that is
// not beside the work folder of the same session root, which is where the settings file of the profile is installed.
func (w *workerSpec) check(args ws1.StartArgs, dir, home string) error {
	if w.launch.Mode != args.Profile || args.ProductMCPAddress == "" || len(args.SystemPrompt) > orch.MaxWorkPromptBytes {
		return ErrInvalid
	}
	if !filepath.IsAbs(dir) || !filepath.IsAbs(home) || filepath.Dir(filepath.Clean(home)) != filepath.Dir(filepath.Clean(dir)) {
		return ErrInvalid
	}
	return nil
}

// instructions returns the text of the system prompt file of a launch: the product prompt followed by the profile
// instructions, or the product prompt alone when the profile has none. A launch without a product prompt gets no
// instructions at all, so the profile never replaces the CLI's own base (IMPL-059 B8 decision 7).
func (w *workerSpec) instructions(product string) string {
	if w == nil || w.launch.Instructions == "" {
		return product
	}
	return product + "\n\n" + w.launch.Instructions
}

// codexWorkerOverrides returns the Codex overrides of a worker launch, in argv order: each whitelisted key of the Codex
// CLI, then each server as an HTTP MCP server on its host route of the session listener, with the session token from
// BREANS_TOOL_TOKEN, its tools listed, the same timeout as the product catalogue, and automatic approval only for a
// ReadOnly server. Every value is encoded as TOML by the JSON encoder, which writes a valid basic string or array here,
// and no value is formatted into the text.
func codexWorkerOverrides(w *workerSpec, address string) ([]string, error) {
	var out []string
	keys := w.launch.CLI[orch.ExecutorCodex]
	for _, key := range slices.Sorted(maps.Keys(keys)) {
		value, err := tomlLiteral(keys[key])
		if err != nil {
			return nil, err
		}
		out = append(out, "-c", key+"="+value)
	}
	for _, s := range w.launch.Servers {
		route, err := orch.WorkerRouteURL(address, s.Name)
		if err != nil {
			return nil, err
		}
		url, err := tomlLiteral(route)
		if err != nil {
			return nil, err
		}
		tools, err := tomlLiteral(s.Tools)
		if err != nil {
			return nil, err
		}
		prefix := "mcp_servers." + s.Name + "."
		// Not required: an external server that does not start must not refuse the whole session; its tools are then simply absent.
		lines := []string{
			prefix + "url=" + url,
			prefix + "bearer_token_env_var=" + strconv.Quote(workerTokenVariable),
			prefix + "enabled_tools=" + tools,
			prefix + "tool_timeout_sec=" + strconv.Itoa(workerToolTimeoutSeconds),
		}
		if s.ReadOnly {
			lines = append(lines, prefix+`default_tools_approval_mode="auto"`)
		}
		for _, line := range lines {
			out = append(out, "-c", line)
		}
	}
	return out, nil
}

// claudeWorkerSettings returns the settings object of a Claude worker launch: the whitelisted keys of the profile, an
// automatic permission for the tools of each ReadOnly server, and, for a read session, the product's approval hook.
// The product's keys are set after the profile's, so on a shared key the product wins. The servers themselves are not
// here: Claude Code loads MCP servers from --mcp-config files only (a settings probe on 2.1.296 loaded none), and no
// secret or token is part of the settings.
func claudeWorkerSettings(w *workerSpec, self string) ([]byte, error) {
	out := make(map[string]any, len(w.launch.CLI[orch.ExecutorClaude])+2)
	maps.Copy(out, w.launch.CLI[orch.ExecutorClaude])
	allow := []string{}
	for _, s := range w.launch.Servers {
		if !s.ReadOnly {
			continue
		}
		for _, tool := range s.Tools {
			allow = append(allow, "mcp__"+s.Name+"__"+tool)
		}
	}
	out["permissions"] = map[string]any{"allow": allow}
	if w.launch.Mode == orch.WorkProfileRead {
		// The external READ tools of the session are the ones the settings allow: the hook approves exactly those (IMPL-059 B8d2c).
		hooks, err := claudeMCPReadHooks(self, allow)
		if err != nil {
			return nil, err
		}
		out["hooks"] = hooks
	}
	return json.Marshal(out)
}

// claudeProfileSettings returns the settings file of an isolated Claude session with product tools (IMPL-059 D18): the
// settings of its worker profile when it has one; otherwise the read approval hook of a read session, and for a write
// session the product's own empty permission list (a settings object is never empty, as the root launcher requires).
func claudeProfileSettings(w *workerSpec, profile, self string, tools bool) ([]byte, error) {
	if w != nil {
		return claudeWorkerSettings(w, self)
	}
	// Without product tools there is no breans tool for the read hook to approve (IMPL-059 D18).
	if profile == orch.WorkProfileRead && tools {
		settings, err := claudeMCPReadSettings(self)
		return []byte(settings), err
	}
	return []byte(`{"permissions":{"allow":[]}}`), nil
}

// claudeProfileMCP returns the MCP file of an isolated Claude session with product tools (IMPL-059 D18): the product
// declaration on the session listener, as the product catalogue entry declares it, and one entry per server of its worker
// profile on that listener's route. Each entry carries the session token as its bearer; a secret header stays on the host
// route. A server that takes the name of the product entry is refused.
func claudeProfileMCP(address, token string, w *workerSpec) ([]byte, error) {
	if address == "" {
		// A session without product tools has neither declaration nor servers: its MCP file is empty (IMPL-059 D18).
		if w != nil {
			return nil, ErrInvalid
		}
		return []byte(`{"mcpServers":{}}`), nil
	}
	if token == "" {
		return nil, ErrInvalid
	}
	entry := func(url string) map[string]any {
		return map[string]any{"type": "http", "url": url, "alwaysLoad": true, "headers": map[string]string{"Authorization": "Bearer " + token}}
	}
	entries := map[string]any{"breans": entry(address)}
	if w != nil {
		for _, s := range w.launch.Servers {
			route, err := orch.WorkerRouteURL(address, s.Name)
			if err != nil {
				return nil, err
			}
			if _, taken := entries[s.Name]; taken {
				return nil, ErrInvalid
			}
			entries[s.Name] = entry(route)
		}
	}
	return json.Marshal(map[string]any{"mcpServers": entries})
}

// tomlLiteral encodes one value of a whitelisted or validated kind as a TOML literal: a boolean, a string or a list of
// strings. Any other kind is [ErrInvalid].
func tomlLiteral(value any) (string, error) {
	switch v := value.(type) {
	case bool:
		return strconv.FormatBool(v), nil
	case string, []string:
		raw, err := json.Marshal(v)
		return string(raw), err
	}
	return "", ErrInvalid
}
