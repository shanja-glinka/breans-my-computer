package codexcli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	orch "github.com/shanja-glinka/agent-threads/services/main/internal/domain/orchestration"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/platform/processenv"
)

// workPermissions is the name of the permission profile of a Work turn and of its probe.
const workPermissions = "work"

// WorkNetwork is the network setting of the tools of a Work turn, pinned explicitly (D-113 item 1, "as the CLI's default"):
// Codex's default for a sandboxed command is no network, so the value is false. The model's own requests are made by the
// CLI process outside the sandbox and are not affected. Measured on 0.166.0: a loopback connection from the sandbox is refused.
const WorkNetwork = "false"

// workspaceSettings are the `-c` settings that give a Work turn's shell the folder profile: the filesystem permission
// profile, the pinned network value and the tools' environment. They are the same for `codex exec` and `codex sandbox`, so
// the probe checks the settings a turn runs with. deny are further paths the tools can neither read nor write (the CLI
// homes, the service folders of the turn).
func workspaceSettings(ws orch.WorkspaceProfile, deny []string) []string {
	root := map[string]string{`"."`: `"read"`}
	if ws.Writable() {
		root[`"."`] = `"write"`
	}
	for _, path := range ws.ReadOnly {
		if rel, err := filepath.Rel(ws.Folder, path); err == nil && rel != "." {
			root[productFilesystemKey(rel)] = `"read"`
		}
	}
	for _, glob := range ws.DenyGlobs {
		root[productFilesystemKey(glob)] = `"deny"`
	}
	// Codex accepts a glob only with "deny" (measured on 0.166.0: "filesystem glob path only supports deny access"), so the
	// patterns that are read-only for Claude are closed whole here, at any depth, the ones the turn creates included. The
	// exact top-level paths of ReadOnly stay "read", and the deny of the same names wins over them.
	for _, glob := range ws.NoWriteGlobs {
		root[productFilesystemKey(glob)] = `"deny"`
	}
	policy := map[string]string{
		":root":            `"deny"`,
		":minimal":         `"read"`,
		":workspace_roots": inlineTable(root),
		"/proc":            `"deny"`,
		ws.Session:         `"write"`,
	}
	for _, path := range ws.ReadRoots {
		policy[path] = `"read"`
	}
	for _, path := range ws.GitReads {
		policy[path] = `"read"`
	}
	for _, path := range systemConfigReads() {
		policy[path] = `"read"`
	}
	for _, path := range slices.Concat(ws.DenyPaths, deny) {
		if path != "" {
			policy[path] = `"deny"`
		}
	}
	keys := make([]string, 0, len(policy))
	for k := range policy {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	entries := make([]string, len(keys))
	for i, k := range keys {
		entries[i] = productFilesystemKey(k) + "=" + policy[k]
	}
	env := make([]string, 0, 8)
	for _, kv := range ws.ToolEnv() {
		name, value, _ := strings.Cut(kv, "=")
		env = append(env, name+"="+productFilesystemKey(value))
	}
	settings := []string{
		`default_permissions="` + workPermissions + `"`,
		"permissions." + workPermissions + ".filesystem={" + strings.Join(entries, ",") + "}",
		"permissions." + workPermissions + ".network.enabled=" + WorkNetwork,
		`shell_environment_policy.inherit="none"`,
		"shell_environment_policy.set={" + strings.Join(env, ",") + "}",
		`features.shell_snapshot=false`,
		`features.js_repl=false`,
		`features.goals=false`,
		`features.image_generation=false`,
		`features.view_image=false`,
		`features.apply_patch_freeform=false`,
		`features.code_mode={enabled=false,direct_only_tool_namespaces=[]}`,
	}
	return append(settings, mcpSettings(ws.MCP)...)
}

// systemConfigReads are the system configuration paths the tools read besides what Codex calls ":minimal". On macOS a Node
// that is not the system's reads the OpenSSL configuration of the system at start and exits when it may not, so `npm test`
// and every other Node program failed in the sandbox (found on the live stand on 11 November 2026: exit 1 with "OpenSSL
// configuration error ... fopen(/System/Library/OpenSSL//openssl.cnf)"; with the directory readable the tests run). The
// directory holds no data of the owner. A path that does not exist is left out.
func systemConfigReads() []string {
	if runtime.GOOS != "darwin" {
		return nil
	}
	var out []string
	for _, path := range []string{"/System/Library/OpenSSL"} {
		if _, err := os.Lstat(path); err == nil {
			out = append(out, path)
		}
	}
	return out
}

// inlineTable renders a TOML inline table whose keys are already quoted.
func inlineTable(m map[string]string) string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	parts := make([]string, len(keys))
	for i, k := range keys {
		parts[i] = k + "=" + m[k]
	}
	return "{" + strings.Join(parts, ",") + "}"
}

// mcpSettings renders the granted MCP servers: the definition comes from the host's own configuration, the tools are an
// exact allow-list, and secrets reach the server through the named environment variables of the CLI process only.
func mcpSettings(servers []orch.WorkMCP) []string {
	var out []string
	for _, s := range servers {
		prefix := "mcp_servers." + s.Name + "."
		out = append(out, prefix+"command="+productFilesystemKey(s.Command), prefix+"args="+tomlList(s.Args),
			prefix+"env_vars="+tomlList(s.EnvNames()), prefix+"enabled_tools="+tomlList(s.Tools), prefix+"required=false",
			prefix+`default_tools_approval_mode="auto"`, prefix+"tool_timeout_sec=60")
	}
	return out
}

// tomlList renders a TOML array of strings.
func tomlList(values []string) string {
	parts := make([]string, len(values))
	for i, v := range values {
		parts[i] = productFilesystemKey(v)
	}
	return "[" + strings.Join(parts, ",") + "]"
}

// RunWorkspace runs one Work turn under the folder profile: the CLI works in the folder, its shell reads (and in write mode
// writes) only the folder and the session area, and the service files of the turn (system prompt, output schema) stay in the
// turn's own folders outside it. Only the owner's own login on the owner's computer runs it; anything else is refused before a
// process starts.
func (e *Executor) RunWorkspace(ctx context.Context, turn ports.Turn, ws orch.WorkspaceProfile, events chan<- ports.TurnEvent) (ports.TurnResult, error) {
	for _, server := range ws.MCP {
		if server.Name == ports.WorkParticipantMCPName {
			return ports.TurnResult{}, errors.Join(ports.ErrNotStarted, errors.New("the Work participant MCP server name is reserved"))
		}
	}
	if !e.cfg.OwnLogin || turn.CrossPerson || turn.ProviderAPIKey != "" {
		return ports.TurnResult{}, errors.Join(ports.ErrNotStarted, errors.New("work folder profile requires the owner's own login"))
	}
	if turn.Tools == "product-read-v1" {
		return ports.TurnResult{}, errors.Join(ports.ErrNotStarted, errors.New("work folder profile excludes the product catalogue"))
	}
	if err := ws.Validate(); err != nil {
		return ports.TurnResult{}, errors.Join(ports.ErrNotStarted, err)
	}
	return e.run(ctx, turn, &ws, events)
}

// ProbeWorkspace runs the conformance canaries of the folder profile in Codex's real sandbox (`codex sandbox`, no model is
// called) and returns their verdicts. root is a fresh empty directory of the host's state area the caller removes.
func (e *Executor) ProbeWorkspace(ctx context.Context, root, mode string, readRoots []string) (orch.CanaryReport, error) {
	fx, err := orch.NewCanaryFixture(root, mode, readRoots)
	if err != nil {
		return orch.CanaryReport{}, err
	}
	defer fx.Close()
	bin, err := e.cfg.Runner.Resolve(e.cfg.Bin)
	if err != nil {
		return orch.CanaryReport{}, err
	}
	home := filepath.Join(filepath.Dir(fx.Profile.Folder), "denied", "home")
	codexHome := filepath.Join(filepath.Dir(fx.Profile.Folder), "codex-home")
	if err := os.MkdirAll(codexHome, 0o700); err != nil {
		return orch.CanaryReport{}, err
	}
	argv := []string{bin.Path, "sandbox", "-P", workPermissions, "-C", fx.Profile.Folder}
	for _, s := range workspaceSettings(fx.Profile, nil) {
		argv = append(argv, "-c", s)
	}
	argv = append(argv, "--", "/bin/sh", "-c", fx.Script())
	// The adapter's base environment carries the PATH the launcher script of the CLI needs; the probe's own home wins.
	env := processenv.Normalize(slices.Concat(e.cfg.Env, []string{"HOME=" + home, "CODEX_HOME=" + codexHome}, fx.CLIEnv))
	probeCtx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	out, err := e.cfg.Runner.Run(probeCtx, ports.Process{Argv: argv, Env: env, Dir: fx.Profile.Folder, MaxOutput: 1 << 18, Grace: e.cfg.Grace})
	if err != nil {
		return orch.CanaryReport{}, fmt.Errorf("codex sandbox probe: %w", err)
	}
	report := fx.Evaluate(string(out))
	report.Notes = append(report.Notes, "executor=codex", "mode="+mode)
	return report, nil
}
