package claudecli

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"

	orch "github.com/shanja-glinka/agent-threads/services/main/internal/domain/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/producttools"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/platform/safefile"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/platform/standins"
)

// WorkNetwork is the network setting of the tools of a Work turn, pinned explicitly (D-113 item 1, "as the CLI's default"):
// the sandbox of Claude Code lets a command reach only the domains its settings allow, and the default allows none, so the
// value is an empty allowed-domain list with no Unix sockets and no local binding. The model's own requests are made by the
// CLI process outside the sandbox.
const WorkNetwork = "allowedDomains=[]"

// workTools are the tools a Work turn offers: the shell and the file readers, plus the editors in write mode.
func workTools(ws orch.WorkspaceProfile) string {
	if ws.Mode == workbridgev1.WorkspaceNone {
		return ""
	}
	tools := []string{"Bash", "Read", "Glob", "Grep"}
	if ws.Writable() {
		tools = append(tools, "Edit", "Write")
	}
	return strings.Join(tools, ",")
}

// rule renders an absolute path as the permission rule form `Tool(//abs/**)`.
func rule(tool, path string) string { return tool + "(//" + strings.TrimPrefix(path, "/") + "/**)" }

// maxCLITmpBase is the longest base of the CLI's temporary directory Claude Code accepts: it keeps the directory it is given
// only when "<base>/claude-<uid>" is at most 44 bytes, and otherwise falls back to the shared /tmp/claude-<uid> (measured on
// 2.1.316). The base is therefore a short directory of the system temporary area made for the one run.
const maxCLITmpBase = 44 - len("/claude-4294967295")

// newCLITmp makes the run's own temporary base for Claude Code (CLAUDE_CODE_TMPDIR) and returns it with the directory the
// CLI's shell then uses as TMPDIR. Without it the sandbox's TMPDIR is /tmp/claude-<uid>, one directory shared by every run and
// by the owner's other Claude Code sessions (N4). Both are made 0700, the second because Claude Code itself needs it before its
// shell does (see [cliTmpDir]); the caller removes the base after the run.
func newCLITmp() (base, tmpdir string, err error) {
	base, err = os.MkdirTemp(orch.SystemTmp(), "bp")
	if err != nil {
		return "", "", err
	}
	if len(base) > maxCLITmpBase {
		_ = os.Remove(base)
		return "", "", errors.New("the system temporary directory is too long for a per-run CLI temporary directory")
	}
	if resolved, rerr := filepath.EvalSymlinks(base); rerr == nil {
		base = resolved
	}
	tmpdir = cliTmpDir(base)
	if err := os.Mkdir(tmpdir, 0o700); err != nil {
		_ = os.RemoveAll(base)
		return "", "", err
	}
	return base, tmpdir, nil
}

// cliTmpDir is the directory Claude Code gives its shell as TMPDIR when CLAUDE_CODE_TMPDIR is base.
func cliTmpDir(base string) string { return filepath.Join(base, "claude-"+strconv.Itoa(os.Getuid())) }

// systemReadRoots are the system directories the closed read policy leaves open to the shell: the programs and libraries every
// tool needs and the system configuration, and nothing of the owner's. On macOS the symbolic links /var, /etc and /tmp are
// named as well, because the sandbox checks the link itself before it follows it, and /Library/Developer holds the developer
// tools git is a shim for. A directory that does not exist is left out. Measured on 2.1.316 and macOS: git, go, python, sh and
// the usual coreutils run inside this set; a file in the owner's home, in /Users/Shared, in /private/var/folders or in /srv
// is refused.
func systemReadRoots() []string {
	candidates := []string{"/usr", "/bin", "/sbin", "/dev"}
	if runtime.GOOS == "darwin" {
		candidates = append(candidates, "/System", "/private/etc", "/private/var/select", "/Library/Developer", "/var", "/etc", "/tmp")
	} else {
		candidates = append(candidates, "/lib", "/lib32", "/lib64", "/libx32", "/etc")
	}
	var out []string
	for _, path := range candidates {
		if _, err := os.Lstat(path); err == nil {
			out = append(out, path)
		}
	}
	return out
}

// workSettings is the settings file of a Work turn: the sandbox that closes the shell to everything but the folder, the
// toolchain and system minimum and the run's own areas, the permission rules of the file tools, the explicit environment of
// the tools, and no hooks. deny are the paths the tools can neither read nor write besides ws.DenyPaths (the turn's service
// folders). cliTmp is the run's own temporary base (see [newCLITmp]).
//
// Reads are closed as a list of what is allowed: denyRead is the root and allowRead names the folder, the session area, the
// run's temporary base, the toolchain roots and the system minimum. A list of what is forbidden left /srv and any unlisted
// directory readable (D-113 item 1, 3).
//
// hidden are the variables of the CLI's own environment that its tools must not see (see [hiddenEnv]).
func workSettings(ws orch.WorkspaceProfile, deny []string, cliTmp string, hidden ...string) map[string]any {
	return workSettingsFor(runtime.GOOS, ws, deny, cliTmp, hidden)
}

// workSettingsFor is [workSettings] for one system.
func workSettingsFor(goos string, ws orch.WorkspaceProfile, deny []string, cliTmp string, hidden []string) map[string]any {
	if ws.Mode == workbridgev1.WorkspaceNone {
		// No folder and no shell: no hooks, and the granted MCP tools only.
		allow := []string{}
		for _, server := range ws.MCP {
			for _, tool := range server.Tools {
				allow = append(allow, mcpToolRule(server.Name, tool))
			}
		}
		return map[string]any{"disableAllHooks": true, "permissions": map[string]any{"allow": allow, "deny": noFiles()}}
	}
	denied := dedupe(slices.Concat(ws.DenyPaths, deny))
	allowRead := dedupe(slices.Concat([]string{ws.Folder, ws.Session, cliTmp}, ws.ReadRoots, ws.GitReads, systemReadRoots()))
	allowWrite := []string{ws.Session, cliTmp}
	if ws.Writable() {
		allowWrite = append(allowWrite, ws.Folder)
	}
	denyWrite := append([]string{}, ws.ReadOnly...)
	if !ws.Writable() {
		// The working directory is writable by default in Claude Code's sandbox; a read-mode folder is closed explicitly.
		denyWrite = append(denyWrite, ws.Folder)
	}
	for _, glob := range slices.Concat(ws.DenyGlobs, ws.NoWriteGlobs) {
		denyWrite = append(denyWrite, ws.Folder+"/"+glob)
	}
	allow := []string{"Bash", rule("Read", ws.Folder), "Glob", "Grep"}
	// Every list is non-nil: a null in the settings file makes the CLI drop the whole block it sits in.
	permDeny := []string{}
	for _, path := range denied {
		// A permission deny rule also closes the sandbox for the path, and it beats an allowed path inside it, so a broad root
		// that holds an allowed place (the system temporary directory holds the run's own) is left to the sandbox lists.
		if slices.ContainsFunc(allowRead, func(allowed string) bool { return orch.Within(path, allowed) }) {
			continue
		}
		permDeny = append(permDeny, rule("Read", path), rule("Edit", path))
	}
	if ws.Writable() {
		allow = append(allow, rule("Edit", ws.Folder))
	}
	// The file tools are not under the OS sandbox, only under these rules: every path the shell cannot write is denied to them
	// too, nested ones included.
	for _, path := range ws.ReadOnly {
		permDeny = append(permDeny, rule("Edit", path))
	}
	for _, glob := range ws.DenyGlobs {
		permDeny = append(permDeny, globRule("Read", ws.Folder, glob), globRule("Edit", ws.Folder, glob))
	}
	for _, glob := range ws.NoWriteGlobs {
		permDeny = append(permDeny, globRule("Edit", ws.Folder, glob))
	}
	for _, server := range ws.MCP {
		for _, tool := range server.Tools {
			if rule := mcpToolRule(server.Name, tool); !slices.Contains(allow, rule) {
				allow = append(allow, rule)
			}
		}
	}
	env := map[string]string{}
	for _, kv := range ws.ToolEnv() {
		name, value, _ := strings.Cut(kv, "=")
		env[name] = value
	}
	if goos != "darwin" {
		// Claude Code takes this variable for itself too. On Linux it puts the sockets of its sandbox there, and the path of a socket
		// holds 107 bytes, less than the session area of a turn already takes: the sandbox then never starts ("Failed to create bridge
		// sockets after 5 attempts", 2.1.358). Its shell gets this same directory whatever the variable says.
		env["TMPDIR"] = cliTmpDir(cliTmp)
	}
	sandbox := map[string]any{
		"enabled": true, "failIfUnavailable": true, "allowUnsandboxedCommands": false, "autoAllowBashIfSandboxed": true,
		"excludedCommands": []string{},
		"filesystem": map[string]any{
			"allowWrite": allowWrite, "denyWrite": denyWrite,
			"denyRead": []string{string(filepath.Separator)}, "allowRead": allowRead,
		},
		"network": map[string]any{"allowedDomains": []string{}, "allowAllUnixSockets": false, "allowLocalBinding": false},
	}
	if len(hidden) > 0 {
		names := make([]map[string]string, len(hidden))
		for i, name := range hidden {
			names[i] = map[string]string{"name": name, "mode": "deny"}
		}
		sandbox["credentials"] = map[string]any{"envVars": names}
	}
	return map[string]any{
		"disableAllHooks": true,
		"env":             env,
		"permissions": map[string]any{
			"allow":                               allow,
			"deny":                                permDeny,
			"blockReadsOutsideWorkingDirectories": true,
			// The pictures of pages and the attachments of the turn lie in its session area. The file tools open an image only from a
			// working directory, whatever the allow rules say; writing there needs an Edit rule, and there is none.
			"additionalDirectories": []string{ws.Session},
		},
		"sandbox": sandbox,
	}
}

// scrubEnv makes Claude Code take its credentials out of the environment of its tools.
const scrubEnv = "CLAUDE_CODE_SUBPROCESS_ENV_SCRUB=1"

// hideEnv keeps the CLI's own environment, credentials first, from the tools of a Work turn: it returns the variables to add to env
// and the names the sandbox settings must hide.
//
// On macOS that is Claude Code's own scrub. On Linux the scrub brings a sandbox of its own (measured on 2.1.358): it opens /home,
// /root, /tmp, /var, /opt, /run and /mnt for writing, which beats our closed list, and leaves stand-ins such as .env and
// package.json in the folder. There the sandbox settings name every variable the tools do not need, and every credential the scrub
// takes out: a profile launcher (claude-work) may set one after this program has started it. A turn without a folder has no shell and so
// no sandbox, and keeps the scrub everywhere.
func hideEnv(goos, mode string, env []string) (add, hidden []string) {
	if goos == "darwin" || mode == workbridgev1.WorkspaceNone {
		return []string{scrubEnv}, nil
	}
	return nil, dedupe(append(hiddenEnv(env), credentialEnv()...))
}

// credentialEnv are the credentials Claude Code's own scrub takes out of the environment of its tools (tried one by one on 2.1.358).
func credentialEnv() []string {
	return []string{
		"AGENT_PROXY_AUTH_TOKEN", "ANTHROPIC_API_KEY", "ANTHROPIC_AUTH_TOKEN", "ANTHROPIC_AWS_API_KEY", "ANTHROPIC_CUSTOM_HEADERS", "ANTHROPIC_FOUNDRY_API_KEY",
		"ANTHROPIC_FOUNDRY_AUTH_TOKEN", "ANTHROPIC_IDENTITY_TOKEN_FILE", "AWS_ACCESS_KEY_ID", "AWS_BEARER_TOKEN_BEDROCK", "AWS_CONTAINER_AUTHORIZATION_TOKEN",
		"AWS_SECRET_ACCESS_KEY", "AWS_SESSION_TOKEN", "AWS_WEB_IDENTITY_TOKEN_FILE", "AZURE_CLIENT_CERTIFICATE_PASSWORD", "AZURE_CLIENT_CERTIFICATE_PATH",
		"AZURE_CLIENT_SECRET", "CLAUDE_CODE_API_KEY_FILE_DESCRIPTOR", "CLAUDE_CODE_CLIENT_KEY_PASSPHRASE", "CLAUDE_CODE_GATEWAY_TOKEN_FILE_DESCRIPTOR",
		"CLAUDE_CODE_HFI_BEARER_TOKEN", "CLAUDE_CODE_HOST_CREDS_FILE", "CLAUDE_CODE_OAUTH_REFRESH_TOKEN", "CLAUDE_CODE_OAUTH_TOKEN",
		"CLAUDE_CODE_OAUTH_TOKEN_FILE_DESCRIPTOR", "CLAUDE_CODE_SESSIONS_OAUTH_TOKEN", "CLAUDE_CODE_SESSION_ACCESS_TOKEN", "CLAUDE_CODE_SESSION_IDENTITY_TOKEN",
		"CLAUDE_CODE_WEBSOCKET_AUTH_FILE_DESCRIPTOR", "CLAUDE_TRUSTED_DEVICE_TOKEN", "CLOUDSDK_AUTH_ACCESS_TOKEN", "ENVIRONMENT_SERVICE_KEY",
		"GOOGLE_APPLICATION_CREDENTIALS", "MCP_CLIENT_SECRET", "OPENAI_API_KEY", "OTEL_EXPORTER_OTLP_HEADERS", "OTEL_EXPORTER_OTLP_LOGS_HEADERS",
		"OTEL_EXPORTER_OTLP_METRICS_HEADERS", "OTEL_EXPORTER_OTLP_TRACES_HEADERS",
	}
}

// hideStandIns tells the git of the tools about the files that Claude Code's Linux sandbox holds in the folder while a command runs: one for
// every protected path of the profile that does not exist, and for the files Claude Code protects by itself. Without the list git only names
// more files than there are, so a list that cannot be written stops no turn.
func hideStandIns(goos string, ws orch.WorkspaceProfile) {
	if goos != "linux" || ws.Mode == workbridgev1.WorkspaceNone {
		return
	}
	_ = standins.Ignore(ws.Folder, ws.Session, slices.Concat(ws.ReadOnly, orch.WorkspaceNoteDirNames(), standins.Claude()))
}

// hiddenEnv are the names of env the tools do not get: all but the plain facts about the session. What else they need, their profile
// sets by name ([orch.WorkspaceProfile.ToolEnv]).
func hiddenEnv(env []string) []string {
	plain := []string{"PATH", "HOME", "TMPDIR", "LANG", "LANGUAGE", "TERM", "TZ", "USER", "LOGNAME", "SHELL", "PWD", "XDG_CACHE_HOME", "GOCACHE", "npm_config_cache"}
	var hidden []string
	for _, kv := range env {
		name, _, _ := strings.Cut(kv, "=")
		if envName.MatchString(name) && !slices.Contains(plain, name) && !strings.HasPrefix(name, "LC_") && !slices.Contains(hidden, name) {
			hidden = append(hidden, name)
		}
	}
	return hidden
}

var envName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// globRule renders a folder-relative glob as a permission rule: `Tool(//abs/folder/<glob>)`.
func globRule(tool, folder, glob string) string {
	return tool + "(//" + strings.TrimPrefix(folder, "/") + "/" + glob + ")"
}

// dedupe returns paths without repetition and without empty entries, in order.
func dedupe(paths []string) []string {
	var out []string
	for _, p := range paths {
		if p != "" && !slices.Contains(out, p) {
			out = append(out, p)
		}
	}
	return out
}

// mcpConfig is the MCP configuration of a Work turn: the stdio definition from the host's own file. The server's secrets sit
// in the env of its entry, in a 0600 file of the turn's service folder that the tools cannot read and the turn removes; they are
// never in argv, and the CLI's own environment, which its shell inherits, does not hold them.
func mcpConfig(servers []orch.WorkMCP) map[string]any {
	out := map[string]any{}
	for _, s := range servers {
		env := map[string]string{}
		for _, kv := range s.Env {
			name, value, _ := strings.Cut(kv, "=")
			env[name] = value
		}
		// args is never null: a null makes the CLI drop the whole configuration (found by the MCP smoke test).
		out[s.Name] = map[string]any{"type": "stdio", "command": s.Command, "args": append([]string{}, s.Args...), "env": env}
	}
	return map[string]any{"mcpServers": out}
}

// workFiles writes the settings and, when MCP is granted, the MCP configuration into dir, a service folder outside the work
// folder that the tools cannot read, and returns their paths and the cleanup.
func workFiles(dir string, ws orch.WorkspaceProfile, deny []string, cliTmp string, hidden ...string) (settings, mcp string, cleanup func(), err error) {
	return workSkillFiles(dir, ws, deny, cliTmp, ports.Turn{}, hidden...)
}

func workSkillFiles(dir string, ws orch.WorkspaceProfile, deny []string, cliTmp string, turn ports.Turn, hidden ...string) (settings, mcp string, cleanup func(), err error) {
	if err := ports.ValidateTelegramTransport(turn); err != nil {
		return "", "", func() {}, err
	}
	settings = filepath.Join(dir, ".breans-work.json")
	cleanup = func() { _ = os.Remove(settings); _ = os.Remove(filepath.Join(dir, ".breans-work-mcp.json")) }
	settingsValue := workSettings(ws, deny, cliTmp, hidden...)
	configValue := mcpConfig(ws.MCP)
	if turn.WorkSkillMCPAddress != "" || turn.ComputerHelpAddress != "" {
		permissions := settingsValue["permissions"].(map[string]any)
		permissions["allow"] = append(permissions["allow"].([]string), "WebSearch")
	}
	if turn.WorkSkillMCPAddress != "" {
		permissions := settingsValue["permissions"].(map[string]any)
		allow := permissions["allow"].([]string)
		for _, name := range turn.WorkSkillNames {
			allow = append(allow, mcpToolRule(ports.WorkParticipantMCPName, name))
		}
		// The check of the look of a message is offered beside the frozen catalog (D-183 item 5).
		allow = append(allow, mcpToolRule(ports.WorkParticipantMCPName, producttools.OpRichCheck))
		permissions["allow"] = allow
		configValue["mcpServers"].(map[string]any)[ports.WorkParticipantMCPName] = map[string]any{
			"type": "http", "url": turn.WorkSkillMCPAddress, "alwaysLoad": true,
			"headers": map[string]string{"Authorization": "Bearer " + turn.WorkSkillMCPToken},
		}
	}
	if turn.TelegramMCPAddress != "" {
		// The Telegram tools of a personal Work turn: their own loopback server and exactly the tools the host offered (IMPL-084 phase 3).
		permissions := settingsValue["permissions"].(map[string]any)
		permissions["allow"] = append(permissions["allow"].([]string), telegramAllowedTools(turn)...)
		configValue["mcpServers"].(map[string]any)[ports.TelegramMCPName] = telegramMCPServer(turn)
	}
	if turn.PersonalRoleMCPAddress != "" {
		// The frozen role and skill commands of a computer task's helper (IMPL-085): only exactly those tools, as a personal turn has them.
		permissions := settingsValue["permissions"].(map[string]any)
		permissions["allow"] = append(permissions["allow"].([]string), personalRoleAllowedTools(turn)...)
		configValue["mcpServers"].(map[string]any)[ports.PersonalRoleMCPName] = personalRoleMCPServer(turn)
	}
	if turn.ComputerHelpAddress != "" {
		name := orch.ComputerHelpServerName(ws.MCP)
		permissions := settingsValue["permissions"].(map[string]any)
		allow := append(permissions["allow"].([]string), mcpToolRule(name, "computer_help"))
		if turn.HelperPages {
			allow = append(allow, mcpToolRule(name, "page_look"))
		}
		permissions["allow"] = allow
		configValue["mcpServers"].(map[string]any)[name] = computerHelpConfig(turn.ComputerHelpAddress, turn.ComputerHelpToken)
	}
	files := map[string]any{settings: settingsValue}
	if len(ws.MCP) > 0 || turn.WorkSkillMCPAddress != "" || turn.ComputerHelpAddress != "" || turn.TelegramMCPAddress != "" || turn.PersonalRoleMCPAddress != "" {
		mcp = filepath.Join(dir, ".breans-work-mcp.json")
		files[mcp] = configValue
	}
	for path, value := range files {
		raw, merr := json.Marshal(value)
		if merr != nil {
			cleanup()
			return "", "", func() {}, merr
		}
		if werr := safefile.Write(path, raw, 0o600); werr != nil {
			cleanup()
			return "", "", func() {}, werr
		}
	}
	return settings, mcp, cleanup, nil
}

// workArgs is the argv of a Work turn after the executable.
func workArgs(turn ports.Turn, systemPromptFile string, bare bool, ws orch.WorkspaceProfile, settings, mcp string) []string {
	base := turn
	base.ProfileRequired, base.Tools = false, ""
	args := Args(base, systemPromptFile, bare)
	// Args builds the no-tool argv; the Work profile offers its own tool set and settings file.
	i := slices.Index(args, "--tools")
	args[i+1] = workTools(ws)
	if turn.WorkSkillMCPAddress != "" || turn.ComputerHelpAddress != "" {
		args[i+1] = strings.TrimPrefix(args[i+1]+",WebSearch", ",")
	}
	args = append(args, "--setting-sources", "", "--settings", settings)
	if mcp != "" {
		args = append(args, "--mcp-config", mcp)
	}
	return args
}

// RunWorkspace runs one Work turn under the folder profile: the CLI works in the folder, its shell runs in Claude Code's
// sandbox with the folder (and the session area) as the only writable places and everything else but the system minimum
// closed to reads, and the service files of the turn stay in the turn's own folders outside the folder. Only the owner's own
// login on the owner's computer runs it.
//
// The folder is verified right before the CLI starts and while it runs ([orch.WorkspaceProfile.Guard]); a folder that was
// swapped stops the turn and its result is dropped.
func (e *Executor) RunWorkspace(ctx context.Context, turn ports.Turn, ws orch.WorkspaceProfile, events chan<- ports.TurnEvent) (ports.TurnResult, error) {
	if err := ports.ValidateWorkSkillTransport(turn); err != nil {
		return ports.TurnResult{}, errors.Join(ports.ErrNotStarted, err)
	}
	if err := ports.ValidatePersonalRoleTransport(turn); err != nil {
		return ports.TurnResult{}, errors.Join(ports.ErrNotStarted, err)
	}
	if turn.PersonalRoleMCPAddress != "" && !helperWorkspace(turn, ws) {
		return ports.TurnResult{}, errors.Join(ports.ErrNotStarted, errors.New("personal role tools cannot use a Work workspace profile"))
	}
	if turn.AssistantMCPAddress != "" || turn.AssistantMCPToken != "" || len(turn.AssistantTools) != 0 {
		return ports.TurnResult{}, errors.Join(ports.ErrNotStarted, errors.New("assistant tools cannot use a Work workspace profile"))
	}
	for _, server := range ws.MCP {
		if server.Name == ports.WorkParticipantMCPName {
			return ports.TurnResult{}, errors.Join(ports.ErrNotStarted, errors.New("the Work participant MCP server name is reserved"))
		}
	}
	if !e.cfg.OwnLogin || turn.CrossPerson || turn.ProviderAPIKey != "" || turn.Tools == "product-read-v1" {
		return ports.TurnResult{}, errors.Join(ports.ErrNotStarted, errors.New("work folder profile requires the owner's own login without the product catalogue"))
	}
	if err := ws.Validate(); err != nil {
		return ports.TurnResult{}, errors.Join(ports.ErrNotStarted, err)
	}
	bin, err := e.resolveExecutable()
	if err != nil {
		return ports.TurnResult{}, errors.Join(ports.ErrNotStarted, err)
	}
	if err := managedHooksRefusal(ctx, e.managedSources()); err != nil {
		return ports.TurnResult{}, errors.Join(ports.ErrNotStarted, err)
	}
	if !filepath.IsAbs(turn.Home) {
		return ports.TurnResult{}, errors.Join(ports.ErrNotStarted, errors.New("private service folder required"))
	}
	hideStandIns(runtime.GOOS, ws)
	cliTmp, _, err := newCLITmp()
	if err != nil {
		return ports.TurnResult{}, errors.Join(ports.ErrNotStarted, err)
	}
	defer os.RemoveAll(cliTmp) //nolint:errcheck // the run's own temporary directory
	deny := append([]string{turn.Home, turn.Workdir, turn.CredentialHome, turn.CLIHome, turn.Journal}, turn.ToolDenyPaths...)
	addEnv, hidden := hideEnv(runtime.GOOS, ws.Mode, e.env(turn))
	settings, mcp, cleanup, err := workSkillFiles(turn.Home, ws, deny, cliTmp, turn, hidden...)
	if err != nil {
		return ports.TurnResult{}, errors.Join(ports.ErrNotStarted, err)
	}
	defer cleanup()
	dir := ws.Folder
	if ws.Mode == workbridgev1.WorkspaceNone {
		dir = turn.Workdir
	}
	// The last check before the CLI starts: the folder is the directory the host checked. The CLI's directory is then given by
	// the verified real path, never by a path the work core reported.
	runCtx, finish, err := ws.Guard(ctx)
	if err != nil {
		return ports.TurnResult{}, errors.Join(ports.ErrNotStarted, err)
	}
	result, runErr := e.runProcess(runCtx, turn, events, bin, func(systemFile string) []string {
		return workArgs(turn, systemFile, e.cfg.Bare, ws, settings, mcp)
	}, dir, append(addEnv, "CLAUDE_CODE_TMPDIR="+cliTmp))
	if err := finish(runErr); err != nil && errors.Is(err, orch.ErrWorkspaceChanged) {
		return ports.TurnResult{}, err
	}
	return result, runErr
}

// mcpToolRule is the permission rule that lets one tool of one MCP server run. Claude Code names the tool
// `mcp__<server>__<tool>` with every character outside letters, digits, "_" and "-" written as "_", and a rule is matched against
// that name, so the rule is built from the same spelling ([orch.MCPNameSegment]); the dotted name of the server's own tool
// ("pm2.list") would match nothing and the tool would be refused.
func mcpToolRule(server, tool string) string {
	return "mcp__" + orch.MCPNameSegment(server) + "__" + orch.MCPNameSegment(tool)
}
