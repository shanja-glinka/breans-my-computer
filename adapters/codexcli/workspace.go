package codexcli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"time"

	orch "github.com/shanja-glinka/agent-threads/services/main/internal/domain/orchestration"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/platform/processenv"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/platform/standins"
)

// probeDeny are the closed paths of the probe besides the fixture's own. A turn closes the owner's home and its private CODEX_HOME by
// name, and the folder, the session area and the CLI often lie in that home. On Linux such a rule can close them too, so the probe has
// the same rules there.
func probeDeny(goos string, fx *orch.CanaryFixture, codexHome string) []string {
	if goos != "linux" {
		return nil
	}
	return []string{fx.Root(), codexHome}
}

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
	return workspaceSettingsFor(runtime.GOOS, ws, deny)
}

// workspaceSettingsFor is [workspaceSettings] for one system. Linux differs in two ways, both measured on 0.180.0. Codex starts
// itself again inside its sandbox, so the sandbox must see the program file (ws.Program), wherever it is installed. And a place that may only be
// read stays closed when an explicit rule closes a directory above it, however exact its own rule is; the root is closed anyway,
// so such a directory gets no rule of its own.
//
// /proc has no rule on any system: a sandboxed command has a process namespace of its own with a fresh /proc, which shows it
// nothing of the computer (the probe checks that), and Codex refuses a profile that closes it since 0.180.0.
func workspaceSettingsFor(goos string, ws orch.WorkspaceProfile, deny []string) []string {
	root := map[string]string{`"."`: `"read"`}
	if ws.Writable() {
		root[`"."`] = `"write"`
	}
	inFolder := func(rel, access string) {
		if goos != "linux" || hasPlace(filepath.Join(ws.Folder, rel)) {
			root[productFilesystemKey(rel)] = access
		}
	}
	for _, path := range ws.ReadOnly {
		if rel, err := filepath.Rel(ws.Folder, path); err == nil && rel != "." {
			inFolder(rel, `"read"`)
		}
	}
	for _, glob := range ws.DenyGlobs {
		inFolder(glob, `"deny"`)
	}
	// Codex accepts a glob only with "deny" (measured on 0.166.0: "filesystem glob path only supports deny access"), so the
	// patterns that are read-only for Claude are closed whole here, at any depth, the ones the turn creates included. The
	// exact top-level paths of ReadOnly stay "read", and the deny of the same names wins over them.
	for _, glob := range ws.NoWriteGlobs {
		inFolder(glob, `"deny"`)
	}
	policy := map[string]string{
		":root":            `"deny"`,
		":minimal":         `"read"`,
		":workspace_roots": inlineTable(root),
		ws.Session:         `"write"`,
	}
	reads := slices.Concat(ws.ReadRoots, ws.GitReads, systemConfigReads(goos))
	if goos == "linux" && ws.Program != "" {
		reads = append(reads, ws.Program)
	}
	for _, path := range reads {
		policy[path] = `"read"`
	}
	denied := slices.Concat(ws.DenyPaths, deny)
	if goos == "linux" {
		denied = closedByRule(realPaths(denied), append(reads, ws.Folder, ws.Session))
	}
	for _, path := range denied {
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
func systemConfigReads(goos string) []string {
	if goos != "darwin" {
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

// hasPlace reports whether path could exist: no file stands where one of its directories would be. In a box .git is a file, so .git/hooks
// has no place, and Codex on Linux fails on a rule for it.
func hasPlace(path string) bool {
	_, err := os.Lstat(path)
	return !errors.Is(err, syscall.ENOTDIR)
}

// realPaths follows the links of the paths. The opened places are real paths, and a home that is reached through a link holds them too.
func realPaths(paths []string) []string {
	out := slices.Clone(paths)
	for i, path := range out {
		if target, err := filepath.EvalSymlinks(path); path != "" && err == nil {
			out[i] = target
		}
	}
	return out
}

// closedByRule are the paths of denied that need a rule of their own: all but the directories that hold an opened place and lie in
// none. Such a directory is closed with the root, and its rule would close the opened place too.
func closedByRule(denied, opened []string) []string {
	return slices.DeleteFunc(slices.Clone(denied), func(path string) bool {
		return path == "" ||
			slices.ContainsFunc(opened, func(open string) bool { return orch.Within(path, open) }) &&
				!slices.ContainsFunc(opened, func(open string) bool { return orch.Within(open, path) })
	})
}

// nativeExecutable is the program file that runs on Linux when path is started, or nothing when that is not known. An npm installation
// starts a script, which starts the program file of the platform package beside it or under it. Any other script is a launcher of the
// owner: it may hold a key, so it is not opened to the tools. A Codex it starts out of a closed place then has no work folder, and one
// from a system directory needs no rule.
func nativeExecutable(path string) string {
	entry, ok := strings.CutSuffix(path, "/bin/codex.js")
	if !ok {
		if isProgramFile(path) {
			return path
		}
		return ""
	}
	name := "codex-" + runtime.GOOS + "-" + strings.Replace(runtime.GOARCH, "amd64", "x64", 1)
	for _, dir := range []string{filepath.Join(entry, "node_modules", "@openai", name), filepath.Join(filepath.Dir(entry), name)} {
		if found, _ := filepath.Glob(filepath.Join(dir, "vendor", "*", "bin", "codex")); len(found) == 1 {
			if native, err := filepath.EvalSymlinks(found[0]); err == nil && isProgramFile(native) {
				return native
			}
		}
	}
	return ""
}

// isProgramFile reports a compiled program of Linux.
func isProgramFile(path string) bool {
	f, err := os.Open(path) //nolint:gosec // the CLI of this computer
	if err != nil {
		return false
	}
	defer func() { _ = f.Close() }()
	magic := make([]byte, 4)
	_, err = io.ReadFull(f, magic)
	return err == nil && string(magic) == "\x7fELF"
}

// hideStandIns tells the git of the tools about the files that Codex's Linux sandbox holds in the folder while a command runs: one for
// every protected path of the profile that does not exist. Without the list git only names more files than there are, so a list that cannot
// be written stops no turn.
func hideStandIns(goos string, ws orch.WorkspaceProfile) {
	if goos != "linux" || ws.Mode == workbridgev1.WorkspaceNone {
		return
	}
	_ = standins.Ignore(ws.Folder, ws.Session, slices.Concat(ws.ReadOnly, orch.WorkspaceNoteDirNames()))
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
	for attempt := 1; ; attempt++ {
		result, err := e.run(ctx, turn, &ws, events)
		if attempt == sandboxStarts || !sandboxCollided(err) {
			return result, err
		}
		select {
		case <-ctx.Done():
			return result, err
		case <-time.After(time.Duration(attempt) * 300 * time.Millisecond):
		}
	}
}

// sandboxStarts is how many times a turn is started when its sandbox collides with another one.
const sandboxStarts = 4

// sandboxCollided reports a turn that never started because another sandbox of the same folder was coming up or going away at that
// moment. On Linux Codex lays a stand-in over every protected path that does not exist and takes it away after each command; a start
// that lists the folder just then fails on the name that vanished (seen on 0.180.0). Nothing reached the provider, so the turn is
// simply started again.
func sandboxCollided(err error) bool {
	if !errors.Is(err, ports.ErrNotStarted) {
		return false
	}
	text := err.Error()
	var tailed interface{ StderrTail() string }
	if errors.As(err, &tailed) {
		text += tailed.StderrTail()
	}
	return strings.Contains(text, "failed to enumerate unreadable glob paths") && strings.Contains(text, "No such file or directory")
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
	fx.Profile.Program = nativeExecutable(bin.Path)
	argv := []string{bin.Path, "sandbox", "-P", workPermissions, "-C", fx.Profile.Folder}
	for _, s := range workspaceSettings(fx.Profile, probeDeny(runtime.GOOS, fx, codexHome)) {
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
	if !fx.Finished(string(out)) && !report.Breached() {
		return orch.CanaryReport{}, errors.New("codex sandbox probe: the script did not run through")
	}
	return report, nil
}
