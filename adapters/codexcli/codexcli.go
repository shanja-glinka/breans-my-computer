package codexcli

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/producttools"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/clisupport"
	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/models"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/hostworker/clipolicy"

	orch "github.com/shanja-glinka/agent-threads/services/main/internal/domain/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/platform/codexhistory"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/platform/codexcatalogfile"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/platform/codexpromptfile"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/platform/processenv"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/platform/safefile"
)

// PinnedVersion is the newest CLI version whose help output this adapter was
// checked against; it is not a pin (D-172): any version inside the range of
// [clisupport.RangeOf] runs, a version outside it blocks the route instead of
// degrading, and the probe reports only checked versions as verified.
const PinnedVersion = clisupport.CodexChecked

// ChannelSystem is the TurnResult.Channel of instructions that reached the
// request's system slot: model_instructions_file of a non-lite model. Other
// turns report no channel, because their model protocol is not verified here.
const ChannelSystem = "system"

// Config configures the adapter.
type Config struct {
	// ManagedVersion is set only for a verified installed personal copy.
	ManagedVersion string
	Bin            string // executable name or path, HOST_CODEX_BIN
	Runner         ports.ProcessRunner
	// CodexHome is the principal's CODEX_HOME holding its CLI login; empty
	// uses the turn's isolated home (API key principals).
	CodexHome string
	// ModelCatalogFile optionally supplies an absolute private complete model catalog.
	// It wins over the bundled fresh product-read Luna default. All other turns
	// keep native discovery when empty; an absent requested model refuses the turn.
	ModelCatalogFile string
	// Env is the base environment of every process of the adapter, the
	// probe included (PATH, locale, an api_key principal's key). Never
	// service keys.
	Env []string
	// Overrides are extra `-c key=value` settings of the deployment, e.g.
	// openai_base_url for a synthetic endpoint. Never prompt content.
	Overrides []string
	// NativeImages starts the isolated app-server image turn on the resolved selected CLI.
	NativeImages func(context.Context, ports.AgentServerSpec, string, string, string) (ports.TurnResult, error)
	Grace        time.Duration
	// AllowVersion accepts a CLI version outside the supported range; only
	// synthetic tests set it.
	AllowVersion bool
	// Isolated is set only when the deployment runs the CLI under its own
	// UID or namespace. The pinned CLI keeps its shell tool even in a
	// read-only sandbox, which can read any file and process environment of
	// the host user (host key, other sessions). Without isolation the route
	// is blocked for tools:none (CAPABILITIES.md).
	Isolated bool
	// OwnLogin is set only on a personal worker on its owner's computer
	// (IMPL-050 owner model 4): the CLI runs as the current user with the
	// owner's existing login. HOME stays unchanged; fresh product-read Run calls
	// use a private CODEX_HOME linked to the owner's File-store login. The separate
	// interactive main launcher keeps its existing owner configuration.
	OwnLogin bool
}

// Executor runs Codex turns. Only the identity of a verified managed CLI
// is cached across turns. Login and turn data are never cached here.
type Executor struct {
	cfg     Config
	managed atomic.Pointer[ports.Binary]
}

var _ ports.CLIExecutor = (*Executor)(nil)

// New builds the adapter.
func New(cfg Config) *Executor {
	if cfg.Grace <= 0 {
		cfg.Grace = 2 * time.Second
	}
	return &Executor{cfg: cfg}
}

// Features is the capability matrix row of the pinned version.
func Features() []string {
	return []string{"start", "resume", "cancel", "model", "effort", "output_schema", "usage", "system:base-instructions-file", "tools:none", "tools:product-read-v1", "mcp:per-job", "native-fallback:protected", "sandbox:read-only"}
}

// Probe implements [ports.CLIExecutor]: `codex --version` and the binary
// digest. No model is called.
func (e *Executor) Probe(ctx context.Context) (ports.Capabilities, error) {
	bin, err := e.cfg.Runner.Resolve(e.cfg.Bin)
	if err != nil {
		return ports.Capabilities{}, err
	}
	caps := ports.Capabilities{Executor: "codex", BinaryDigest: bin.Digest, Features: Features()}
	if err := ctx.Err(); err != nil {
		return ports.Capabilities{}, err
	}
	// Only a retained managed copy with the exact contents probed at startup
	// can reuse its version. Login and feature availability are always live.
	if known := e.managed.Load(); known != nil && *known == bin {
		caps.CLIVersion = e.cfg.ManagedVersion
	} else {
		out, err := e.cfg.Runner.Run(ctx, ports.Process{Argv: []string{bin.Path, "--version"}, Env: e.env(ports.Turn{}), MaxOutput: 1 << 16, Grace: e.cfg.Grace})
		if err != nil {
			return ports.Capabilities{}, fmt.Errorf("codex --version: %w", err)
		}
		// The whole version token is taken, so a prerelease or build suffix ("0.169.0-alpha.1") reaches the range check and is
		// refused there, instead of passing as its stable prefix.
		if m := regexp.MustCompile(`codex-cli ([0-9A-Za-z][0-9A-Za-z.+-]*)`).FindSubmatch(out); m != nil {
			caps.CLIVersion = string(m[1])
		}
		if e.cfg.OwnLogin && e.cfg.ManagedVersion != "" && caps.CLIVersion == e.cfg.ManagedVersion && bin.Digest != "" && bin.LauncherTarget == "" && bin.Path == e.cfg.Bin {
			e.managed.CompareAndSwap(nil, &bin)
		}
	}
	caps.VerifiedVersion = clisupport.Verified(clisupport.Codex, caps.CLIVersion)
	// The platform host and the owner's own computer run the versions inside the registry's range (D-172);
	// the own-computer words differ only in telling the owner what to do.
	blocked := clisupport.Block(clisupport.Codex, caps.CLIVersion, e.cfg.OwnLogin)
	switch {
	case blocked != "" && !e.cfg.AllowVersion:
		caps.Blocked = blocked
	case !e.cfg.Isolated && !e.cfg.OwnLogin:
		// The owner's own computer runs the read-only sandbox in the
		// worker's session folder with the owner's own files and login.
		caps.Blocked = "shell tool without process isolation"
	}
	if caps.Blocked == "" {
		caps.Login = e.LoginState(ctx)
		if e.cfg.NativeImages != nil && e.cfg.OwnLogin && caps.Login == ports.LoginPresent && !launchesWithAPIKey(e.env(ports.Turn{})) {
			caps.Features = append(caps.Features, ports.NativeImageFeature)
		}
	}
	return caps, nil
}

func (e *Executor) env(turn ports.Turn) []string {
	env := append(append([]string{}, turn.Env...), e.cfg.Env...)
	if turn.ComputerHelpToken != "" {
		env = append(env, "BREANS_COMPUTER_HELP_TOKEN="+turn.ComputerHelpToken)
	}
	if turn.MCPToken != "" {
		env = append(env, "BREANS_TOOL_TOKEN="+turn.MCPToken)
	}
	if turn.RichCheckToken != "" {
		env = append(env, richCheckTokenEnv+"="+turn.RichCheckToken)
	}
	if turn.WorkSkillMCPToken != "" {
		env = append(env, workSkillTokenEnv+"="+turn.WorkSkillMCPToken)
	}
	if turn.PersonalRoleMCPToken != "" {
		env = append(env, personalRoleTokenEnv+"="+turn.PersonalRoleMCPToken)
	}
	if turn.AssistantMCPToken != "" {
		env = append(env, assistantTokenEnv+"="+turn.AssistantMCPToken)
	}
	if turn.TelegramMCPToken != "" {
		env = append(env, telegramTokenEnv+"="+turn.TelegramMCPToken)
	}
	home := e.cfg.CodexHome
	if turn.ProviderAPIKey != "" {
		// A user's own key (IMPL-050 D-B) runs in the turn's isolated home,
		// never beside a principal login, and only in this process; it
		// overrides any deployment key of the adapter base environment.
		home = filepath.Join(turn.Home, ".codex")
		env = append(env, "CODEX_API_KEY="+turn.ProviderAPIKey, "OPENAI_API_KEY="+turn.ProviderAPIKey, "CODEX_HOME="+home)
		return processenv.Normalize(env)
	}
	if e.cfg.OwnLogin {
		return processenv.Normalize(env)
	}
	if turn.LoginBind == "codex" && turn.CLIHome != "" {
		// The login is one file bound into the attempt's CLI folder; HOME is the session's home,
		// never the principal folder (IMPL-059 B2b).
		env = append(env, "HOME="+turn.Home, "CODEX_HOME="+turn.CLIHome)
		return processenv.Normalize(env)
	}
	if turn.CredentialHome != "" {
		home = turn.CredentialHome
		env = append(env, "HOME="+turn.CredentialHome)
	}
	if home == "" && turn.Home != "" {
		home = filepath.Join(turn.Home, ".codex")
	}
	if home != "" {
		env = append(env, "CODEX_HOME="+home)
	}
	return processenv.Normalize(env)
}

// SQLiteHome is the thread database folder of a binding: codex-state in its journal.
func SQLiteHome(journal string) string { return filepath.Join(journal, "codex-state") }

// JournalMounts are the kept directories a login-bound Codex turn needs: the rollouts, which
// the launcher binds into the CLI folder. The thread database folder is plain writable space of
// the session root.
func JournalMounts(journal string) []string {
	if journal == "" {
		return nil
	}
	return []string{filepath.Join(journal, "sessions")}
}

// Args builds the argv of one turn after the executable. schemaPath is the
// written output schema or empty; overrides become `-c` settings.
func Args(turn ports.Turn, schemaPath string, overrides []string) []string {
	return args(turn, schemaPath, overrides, nil)
}

// args builds the argv of a turn without the host's search permission.
func args(turn ports.Turn, schemaPath string, overrides []string, ws *orch.WorkspaceProfile) []string {
	return argsWith(turn, schemaPath, overrides, ws, false)
}

// argsWith builds the argv of one turn; ws, when set, replaces the personal deny profile with the Work folder profile and makes
// the folder the CLI's directory (IMPL-067 B4). search is the host's permission for public web search
// ([clipolicy.WebSearchAllowed]); a product-catalogue turn gets live search with it and none without it (IMPL-083 phase 3 final
// review F11).
func argsWith(turn ports.Turn, schemaPath string, overrides []string, ws *orch.WorkspaceProfile, search bool) []string {
	common := []string{"--json", "--skip-git-repo-check", "--ignore-user-config", "--ignore-rules"}
	for _, o := range overrides {
		common = append(common, "-c", o)
	}
	// Automatic jobs carry explicit product instructions, including PROFILE.
	// The interactive main-session launcher owns its separate native profile.
	for _, setting := range []string{
		`project_doc_max_bytes=0`,
		`agents.enabled=false`,
		`features.multi_agent_v2=false`,
		`features.multi_agent=false`,
		`skills.include_instructions=false`,
		`features.plugins=false`,
		`features.recommended_plugins=false`,
	} {
		common = append(common, "-c", setting)
	}
	switch {
	case turn.Tools == "product-read-v1":
		settings := append(productSettings(turn), personalRoleSettings(turn)...)
		settings = append(settings, webSearchSetting(search))
		for _, setting := range settings {
			common = append(common, "-c", setting)
		}
		common = append(common, "--strict-config")
	case ws != nil:
		if turn.PersonalRoleMCPAddress != "" && !helperWorkspace(turn, *ws) {
			return append(common, "--invalid-personal-role-work-combination")
		}
		// The Work folder profile (D-113) replaces the deny profile: shell in the folder only.
		deny := append([]string{turn.CredentialHome, turn.Home, turn.CLIHome, turn.Journal, turn.Workdir}, turn.ToolDenyPaths...)
		settings := workspaceSettings(*ws, deny)
		if ws.Mode == workbridgev1.WorkspaceNone {
			// No folder: the deny profile of the personal machine plus the granted MCP tools, and no shell.
			settings = append(profileSettings(turn), mcpSettings(ws.MCP)...)
		}
		if turn.WorkSkillMCPAddress != "" || turn.ComputerHelpAddress != "" {
			settings = append(settings, webSearchSetting(true))
		}
		settings = append(settings, workSkillSettings(turn, *ws)...)
		settings = append(settings, personalRoleSettings(turn)...)
		for _, setting := range settings {
			common = append(common, "-c", setting)
		}
		common = append(common, "--strict-config")
	case profile(turn):
		// The personal deny profile replaces the read-only sandbox of a non-catalogue turn (D-92 item 8).
		settings := append(profileSettings(turn), personalRoleSettings(turn)...)
		for _, setting := range settings {
			common = append(common, "-c", setting)
		}
		common = append(common, "--strict-config")
	}
	for _, setting := range richCheckSettings(turn) {
		common = append(common, "-c", setting)
	}
	for _, setting := range computerHelpSettings(turn, ws) {
		common = append(common, "-c", setting)
	}
	for _, setting := range computerUseSettings(turn) {
		common = append(common, "-c", setting)
	}
	if turn.AssistantMCPAddress != "" && turn.Tools == "none" || turn.Tools == producttools.FactsPolicy && turn.RichCheckAddress != "" {
		common = append(common, "-c", webSearchSetting(true))
	}
	for _, setting := range assistantSettings(turn) {
		common = append(common, "-c", setting)
	}
	for _, setting := range telegramSettings(turn) {
		common = append(common, "-c", setting)
	}
	common = withTelegramNamespace(withAssistantNamespace(withComputerUseNamespace(finalCodeMode(common), turn), turn), turn)
	if turn.LoginBind == "codex" {
		// The login is the bound file; the thread database lives in the journal of the binding, so
		// resuming a session does not depend on how `exec resume` finds a rollout (IMPL-059 B2b N2).
		common = append(common, "-c", `cli_auth_credentials_store="file"`)
		if turn.Journal != "" {
			common = append(common, "-c", "sqlite_home="+strconv.Quote(SQLiteHome(turn.Journal)))
		}
	}
	// After the worker's overrides, so the product wins: a prompt never reaches the shared
	// history.jsonl of the login folder (D-87).
	common = append(common, "-c", codexhistory.Setting)
	if turn.NoSessionPersistence() {
		// A turn that admits screenshots keeps no rollout, a task session included: the rollout would keep every image the model was shown
		// (D-156 point 6; `codex exec --ephemeral`, codex-rs/exec/src/cli.rs). Nothing resumes it; the next turn starts from its whole input.
		common = append(common, "--ephemeral")
	}
	if schemaPath != "" {
		common = append(common, "--output-schema", schemaPath)
	}
	if turn.Model != "" {
		common = append(common, "-m", turn.Model)
	}
	if turn.Effort != "" {
		common = append(common, "-c", fmt.Sprintf("model_reasoning_effort=%q", turn.Effort))
	}
	for _, p := range turn.Prepared {
		if p.ImagePath != "" {
			common = append(common, "-i", p.ImagePath)
		}
	}
	if turn.Mode == ports.TurnResume {
		// resume has no -s/-C flags in the pinned help: the sandbox is set
		// through -c and the working directory is the process cwd. The personal
		// deny profile is the sandbox of its turn instead.
		args := append([]string{"exec", "resume"}, common...)
		if profile(turn) || ws != nil {
			return append(args, turn.NativeHandle, "-")
		}
		return append(args, "-c", `sandbox_mode="read-only"`, turn.NativeHandle, "-")
	}
	args := append([]string{"exec"}, common...)
	if ws != nil && ws.Mode != workbridgev1.WorkspaceNone {
		return append(args, "-C", ws.Folder, "-")
	}
	if turn.Tools == "product-read-v1" || profile(turn) {
		return append(args, "-C", turn.Workdir, "-")
	}
	return append(args, "-s", "read-only", "-C", turn.Workdir, "-")
}

// finalCodeMode keeps only the last features.code_mode setting of argv: the computer-help list (D-155) is built to replace the
// product, profile or Work one, and a single setting leaves no earlier namespace list for a reader or for Codex to merge.
func finalCodeMode(argv []string) []string {
	last := -1
	for i := 0; i+1 < len(argv); i++ {
		if argv[i] == "-c" && strings.HasPrefix(argv[i+1], "features.code_mode=") {
			last = i
		}
	}
	if last < 0 {
		return argv
	}
	out := make([]string, 0, len(argv))
	for i := 0; i < len(argv); i++ {
		if i != last && i+1 < len(argv) && argv[i] == "-c" && strings.HasPrefix(argv[i+1], "features.code_mode=") {
			i++
			continue
		}
		out = append(out, argv[i])
	}
	return out
}

// profile reports whether the turn runs under the personal deny profile instead of the read-only sandbox:
// a profile-required turn that is not the product catalogue (whose own profile is productSettings).
func profile(turn ports.Turn) bool {
	return turn.ProfileRequired && turn.Tools != "product-read-v1"
}

// Prompt is the user-message stdin of a turn. Application instructions are
// loaded separately through the pinned model_instructions_file configuration.
// Attachments add one status line each, fetched documents' text and, via
// -i in [Args], fetched images (as the removed SDK path did).
func Prompt(turn ports.Turn) []byte {
	text := turn.UserPrompt
	if len(turn.Prepared) == 0 {
		return []byte(text)
	}
	var notes, docs strings.Builder
	for i, p := range turn.Prepared {
		if i > 0 {
			notes.WriteString("\n")
		}
		notes.WriteString(p.Note)
		if p.DocumentText != "" {
			docs.WriteString("\n\n### " + p.Name + "\n" + p.DocumentText)
		}
	}
	return []byte(text + "\n\n## Вложения\n" + notes.String() + docs.String())
}

// Run implements [ports.CLIExecutor].
func (e *Executor) Run(ctx context.Context, turn ports.Turn, events chan<- ports.TurnEvent) (ports.TurnResult, error) {
	return e.run(ctx, turn, nil, events)
}

// run is the turn of Run and of [Executor.RunWorkspace]; ws is the Work folder profile or nil.
func (e *Executor) run(ctx context.Context, turn ports.Turn, ws *orch.WorkspaceProfile, events chan<- ports.TurnEvent) (result ports.TurnResult, runErr error) {
	if err := ports.ValidateWorkSkillTransport(turn); err != nil {
		return ports.TurnResult{}, errors.Join(ports.ErrNotStarted, err)
	}
	if err := ports.ValidatePersonalRoleTransport(turn); err != nil {
		return ports.TurnResult{}, errors.Join(ports.ErrNotStarted, err)
	}
	if turn.NoSessionPersistence() && turn.Mode == ports.TurnResume {
		// An image turn keeps no session and never goes on in one: the session would take its screenshots (D-156 point 6).
		return ports.TurnResult{}, errors.Join(ports.ErrNotStarted, errors.New("a turn that admits images does not resume a native session"))
	}
	if turn.PersonalRoleMCPAddress != "" && ws != nil && !helperWorkspace(turn, *ws) {
		return ports.TurnResult{}, errors.Join(ports.ErrNotStarted, errors.New("personal role tools cannot use a Work workspace profile"))
	}
	if turn.PersonalRoleMCPAddress != "" && ws == nil && !profile(turn) && turn.Tools != "product-read-v1" {
		return ports.TurnResult{}, errors.Join(ports.ErrNotStarted, errors.New("personal role tools require the personal task profile"))
	}
	if err := ports.ValidateAssistantTransport(turn); err != nil {
		return ports.TurnResult{}, errors.Join(ports.ErrNotStarted, err)
	}
	if err := ports.ValidateTelegramTransport(turn); err != nil {
		return ports.TurnResult{}, errors.Join(ports.ErrNotStarted, err)
	}
	if turn.AssistantMCPAddress != "" && ws != nil {
		return ports.TurnResult{}, errors.Join(ports.ErrNotStarted, errors.New("assistant tools cannot use a Work workspace profile"))
	}
	if turn.WorkSkillMCPAddress != "" && ws == nil {
		return ports.TurnResult{}, errors.Join(ports.ErrNotStarted, errors.New("native Work skills require a Work workspace profile"))
	}
	if turn.Tools == "product-read-v1" && turn.Mode == ports.TurnResume {
		return ports.TurnResult{}, errors.Join(ports.ErrNotStarted, errors.New("product tools require a fresh scoped turn"))
	}
	if turn.CrossPerson && turn.Mode == ports.TurnResume && turn.Tools != "product-read-v1" {
		// Another person's resume is refused without the catalogue: the deny profile applies to a fresh turn only (D-92 item 8).
		return ports.TurnResult{}, errors.Join(ports.ErrNotStarted, errors.New("cross-person resume requires the product catalogue"))
	}
	overrides := append([]string(nil), e.cfg.Overrides...)
	luna := turn.Mode == ports.TurnStart && turn.Tools == "product-read-v1" && turn.Model == models.Role(models.BundledCatalog, "codex").ID
	// The bundled catalog is the only catalog whose selected model entry is verified
	// non-lite, so only its instructions are reported as the system slot.
	bundledLuna := luna && e.cfg.ModelCatalogFile == ""
	if e.cfg.ModelCatalogFile != "" || luna {
		private, err := codexcatalogfile.Prepare(e.cfg.ModelCatalogFile, turn.Home, turn.Model)
		if err != nil {
			if private != nil {
				err = errors.Join(err, private.Close())
			}
			return ports.TurnResult{}, errors.Join(ports.ErrNotStarted, err)
		}
		defer func() { runErr = errors.Join(runErr, private.Close()) }()
		turn.ToolDenyPaths = append(turn.ToolDenyPaths, private.Directory)
		overrides = append(overrides, codexcatalogfile.Setting(private.File))
	}
	// A Work turn does not use model_instructions_file: it replaces Codex's own base instructions (measured on 0.166.0, see
	// CAPABILITIES.md), and a tool-using turn needs them. Its layers go to AGENTS.md of the turn's private CODEX_HOME below.
	if turn.SystemPrompt != "" && ws == nil {
		if !filepath.IsAbs(turn.Home) {
			return ports.TurnResult{}, errors.Join(ports.ErrNotStarted, errors.New("private Codex instruction home required"))
		}
		private, err := os.MkdirTemp(turn.Home, ".codex-instructions-")
		if err != nil {
			return ports.TurnResult{}, errors.Join(ports.ErrNotStarted, err)
		}
		defer func() { runErr = errors.Join(runErr, os.RemoveAll(private)) }()
		file := filepath.Join(private, "instructions.txt")
		if err := codexpromptfile.Write(file, turn.SystemPrompt); err != nil {
			return ports.TurnResult{}, errors.Join(ports.ErrNotStarted, err)
		}
		turn.ToolDenyPaths = append(turn.ToolDenyPaths, private)
		overrides = append(overrides, codexpromptfile.Setting(file))
	}
	processEnv := e.env(turn)
	// A fresh deny-profile turn of an owner's computer takes the same private login home as a catalogue turn:
	// the owner's global instructions live in CODEX_HOME, which the profile's permissions do not cover (D-92 item 8).
	// A resume keeps its native history home, because the thread it continues lives there.
	// The turn of a task session (IMPL-072 A1) keeps its private home in the persistent session home, for its start and every resume: the thread it
	// goes on in lives there, and the owner's global home is never its history.
	task := e.cfg.OwnLogin && turn.ProviderAPIKey == "" && turn.TaskSession && ws != nil
	if task || (e.cfg.OwnLogin && turn.ProviderAPIKey == "" && turn.Mode != ports.TurnResume && (turn.Tools == "product-read-v1" || profile(turn) || ws != nil)) {
		prepare := prepareBatchHome
		if task {
			prepare = prepareTaskHome
		}
		private, err := prepare(turn.Home, processEnv)
		if err != nil {
			if private != nil {
				err = errors.Join(err, private.close())
			}
			return ports.TurnResult{}, errors.Join(ports.ErrNotStarted, err)
		}
		defer func() { runErr = errors.Join(runErr, private.close()) }()
		turn.ToolDenyPaths = append(turn.ToolDenyPaths, private.path, private.sourceHome, private.sourceAlias)
		processEnv = processenv.Normalize(append(processEnv, "CODEX_HOME="+private.path))
		if ws != nil && turn.SystemPrompt != "" && turn.Mode != ports.TurnResume {
			// The CLI adds <CODEX_HOME>/AGENTS.md to the request after its own base instructions. The home is the turn's own and
			// closed to the tools; a resumed thread already carries the layers in its history.
			if private.keep {
				// The kept home of a task session holds the layers of its earlier start; a new start writes them anew.
				if err := private.root.Remove("AGENTS.md"); err != nil && !errors.Is(err, os.ErrNotExist) {
					return ports.TurnResult{}, errors.Join(ports.ErrNotStarted, err)
				}
			}
			if err := codexpromptfile.Write(filepath.Join(private.path, "AGENTS.md"), turn.SystemPrompt); err != nil {
				return ports.TurnResult{}, errors.Join(ports.ErrNotStarted, err)
			}
		}
	}
	if ws != nil {
		// The server's secrets reach the CLI process, not the shell: the shell environment policy passes nothing through.
		for _, server := range ws.MCP {
			processEnv = append(processEnv, server.Env...)
		}
	}
	if turn.Tools == "product-read-v1" || profile(turn) || ws != nil {
		// Both deny profiles refuse the CLI's own folders: the home and the CODEX_HOME of the process.
		for _, entry := range processEnv {
			name, path, ok := strings.Cut(entry, "=")
			if ok && path != "" && (name == "HOME" || name == "CODEX_HOME") {
				turn.ToolDenyPaths = append(turn.ToolDenyPaths, path)
			}
		}
	}
	bin, err := e.cfg.Runner.Resolve(e.cfg.Bin)
	if err != nil {
		return ports.TurnResult{}, errors.Join(ports.ErrNotStarted, err)
	}
	if ws != nil {
		ws.Program = nativeExecutable(bin.Path)
		hideStandIns(runtime.GOOS, *ws)
	}
	schemaPath := ""
	if len(turn.OutputSchema) > 0 {
		schemaPath = filepath.Join(turn.Workdir, ".output-schema.json")
		schema, err := StrictSchema(turn.OutputSchema)
		if err != nil {
			return ports.TurnResult{}, errors.Join(ports.ErrNotStarted, err)
		}
		if err := safefile.Write(schemaPath, schema, 0o600); err != nil {
			return ports.TurnResult{}, errors.Join(ports.ErrNotStarted, err)
		}
	}
	if turn.Timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, turn.Timeout)
		defer cancel()
	}
	finishGuard := func(runErr error) error { return runErr }
	if ws != nil {
		// The last check before the CLI starts, and a watch while it runs: a folder swapped under the turn stops it and its
		// result is dropped (item 10, N5).
		var guarded context.Context
		var gerr error
		if guarded, finishGuard, gerr = ws.Guard(ctx); gerr != nil {
			return ports.TurnResult{}, errors.Join(ports.ErrNotStarted, gerr)
		}
		ctx = guarded
	}
	// What the rollout of a resumed thread held before the turn, so that only a record this run writes is read after it (review of 17 November).
	rollouts := cliHome(turn, processEnv)
	mark := markRollout(turn, rollouts)
	started := time.Now()
	out, err := e.cfg.Runner.Run(ctx, ports.Process{
		Lifecycle: turn.Lifecycle, OutputClass: turnOutputClass,
		NativeTools:  turn.NativeTools,
		Principal:    turn.Principal,
		LoginBind:    turn.LoginBind,
		Journals:     JournalMounts(turn.Journal),
		LauncherTurn: turn.LauncherTurn,
		Assembled:    turn.Assembled,
		Argv:         append([]string{bin.Path}, argsWith(turn, schemaPath, overrides, ws, clipolicy.WebSearchAllowed(ctx))...), Env: processEnv, Dir: runDir(turn, ws),
		Stdin: Prompt(turn), MaxOutput: turn.ProcessOutputLimit(), ImageAllowance: turn.ImageAllowance(), ImageBytes: imageEcho, MaxRSSKB: turn.MaxRSSMB * 1024, Grace: e.cfg.Grace,
	})
	if gerr := finishGuard(err); errors.Is(gerr, orch.ErrWorkspaceChanged) {
		return ports.TurnResult{}, gerr
	}
	if err != nil {
		// A failed CLI still reports why on stdout (its own failure event):
		// that report leads, the exit status stays joined for its class.
		// Codex reports turn.started before its first model request: a CLI
		// that ended by itself without it provably never reached the provider
		// (no_send, and the reservation returns instead of staying charged).
		// A cancelled or timed-out run returns no output, which proves nothing.
		exited := ports.CLIExited(err)
		began := exited && turnBegan(out)
		var started error
		if exited && !began {
			started = ports.ErrNotStarted
		}
		// The events of a turn that did start reach the host with its failure, so the proof of the start (turn.started) is not lost
		// with the exit status (R8-02); a turn that never started sends none.
		var proof chan<- ports.TurnEvent
		if began {
			proof = events
		}
		if len(out) > 0 {
			if _, report := Parse(out, proof); report != nil {
				return ports.TurnResult{}, errors.Join(report, started, err, refusedBeforeWork(out))
			}
		}
		return ports.TurnResult{}, errors.Join(started, err)
	}
	result, err = parseTurn(out, events, turn.Tools == producttools.FactsPolicy, turn.HelperReads)
	if err != nil {
		if refused := refusedBeforeWork(out); refused != nil {
			err = errors.Join(err, refused)
		}
		return ports.TurnResult{}, err
	}
	if bundledLuna && turn.SystemPrompt != "" {
		result.Channel = ChannelSystem
	}
	result.DurationMS = time.Since(started).Milliseconds()
	result.Model = turn.Model
	if result.Usage != nil {
		result.Usage.Model = turn.Model
		// The usage of this turn alone and the context of its last call, from the rollout the CLI wrote (IMPL-072 A2).
		turnUsage(result.Usage, mark, rollouts, result.NativeHandle)
	}
	return result, nil
}

// runDir is the directory the CLI process starts in: the work folder of a Work turn, otherwise the turn's own folder.
func runDir(turn ports.Turn, ws *orch.WorkspaceProfile) string {
	if ws != nil && ws.Mode != workbridgev1.WorkspaceNone {
		return ws.Folder
	}
	return turn.Workdir
}

// Error is a CLI-reported failure. Detail is the CLI's own message for
// operator logs; Safe keeps it out of receipts.
type Error struct{ Kind, Detail string }

func (e *Error) Error() string { return strings.TrimSpace("codex: " + e.Kind + " " + e.Detail) }

// Safe returns the diagnostic class only.
func (e *Error) Safe() string { return "codex_" + e.Kind }

type event struct {
	Type     string `json:"type"`
	ThreadID string `json:"thread_id"`
	Message  string `json:"message"`
	Error    *struct {
		Message string `json:"message"`
	} `json:"error"`
	Item *struct {
		Type string `json:"type"`
		Text string `json:"text"`
	} `json:"item"`
	Usage *struct {
		InputTokens       int64 `json:"input_tokens"`
		CachedInputTokens int64 `json:"cached_input_tokens"`
		OutputTokens      int64 `json:"output_tokens"`
	} `json:"usage"`
}

// turnBegan reports whether the stream has a turn.started event of its own: a line that is a JSON object whose top-level type is
// turn.started. The one reading decides both the proof that the turn reached the provider and the events handed to the host (R8-02,
// round 9); a substring would miss the same event written with spaces and take a nested field of that name for it.
func turnBegan(out []byte) bool {
	scanner := bufio.NewScanner(bytes.NewReader(out))
	scanner.Buffer(make([]byte, 64<<10), 16<<20)
	for scanner.Scan() {
		line := bytes.TrimSpace(scanner.Bytes())
		if len(line) == 0 || line[0] != '{' {
			continue
		}
		// The same reading as [Parse]: a line it cannot decode is no event there, so it is none here.
		var ev event
		if json.Unmarshal(line, &ev) == nil && ev.Type == "turn.started" {
			return true
		}
	}
	return false
}

// refusedBeforeWork returns [ports.ErrRefusedBeforeWork] when the stream of a failed turn holds only events the adapter knows to carry no
// action: the thread and turn starts, the failure and its error, and reasoning items. Any other item (a command, a change, a tool call, a
// message), an event of a type the adapter does not know, a nonblank line that is not a JSON object, or an empty stream proves nothing,
// and it returns nil (D-192 item 13).
func refusedBeforeWork(out []byte) error {
	seen := false
	scanner := bufio.NewScanner(bytes.NewReader(out))
	scanner.Buffer(make([]byte, 64<<10), 16<<20)
	for scanner.Scan() {
		line := bytes.TrimSpace(scanner.Bytes())
		if len(line) == 0 {
			continue
		}
		if line[0] != '{' {
			// A line the adapter cannot read may be the trace of anything the turn did: no proof.
			return nil
		}
		var ev struct {
			Type string `json:"type"`
			Item *struct {
				Type string `json:"type"`
			} `json:"item"`
		}
		if json.Unmarshal(line, &ev) != nil {
			return nil
		}
		switch ev.Type {
		case "thread.started", "turn.started", "turn.failed", "error":
		case "item.started", "item.updated", "item.completed":
			if ev.Item == nil || ev.Item.Type != "reasoning" {
				return nil
			}
		default:
			return nil
		}
		seen = true
	}
	if scanner.Err() != nil || !seen {
		return nil
	}
	return ports.ErrRefusedBeforeWork
}

// Parse reads `codex exec --json` JSONL: thread.started carries the native
// session id, the last completed agent_message is the answer and
// turn.completed carries per-turn usage. turn.failed or a stream without
// turn.completed fails the turn; "error" events are reconnect notices.
func Parse(out []byte, events chan<- ports.TurnEvent) (ports.TurnResult, error) {
	return parseTurn(out, events, false, nil)
}

func parseTurn(out []byte, events chan<- ports.TurnEvent, facts bool, reads ports.HelperReads) (ports.TurnResult, error) {
	var result ports.TurnResult
	completed, lastError, begun := false, "", false
	scanner := bufio.NewScanner(bytes.NewReader(out))
	scanner.Buffer(make([]byte, 64<<10), 16<<20)
	for scanner.Scan() {
		line := bytes.TrimSpace(scanner.Bytes())
		if len(line) == 0 {
			continue
		}
		var ev event
		if line[0] != '{' || json.Unmarshal(line, &ev) != nil {
			if reads != nil {
				reads.Foreign()
			}
			continue
		}
		if reads != nil {
			observeHelperEvent(reads, ev, line)
		}
		begun = begun || ev.Type == "turn.started"
		// A turn.failed that no turn.started came before ends a turn that never began: it is no proof of a start (R10-01).
		if events != nil && (ev.Type != "turn.failed" || begun) {
			if facts && ev.Item != nil && ev.Item.Type == "web_search" {
				events <- ports.TurnEvent{Type: "web_search"}
			}
			events <- ports.TurnEvent{Type: ev.Type}
		}
		switch ev.Type {
		case "thread.started":
			result.NativeHandle = ev.ThreadID
		case "item.completed":
			if ev.Item != nil && ev.Item.Type == "web_search" {
				result.WebChecked = true
			}
			if ev.Item != nil && ev.Item.Type == "agent_message" {
				result.RawText = ev.Item.Text
			}
		case "turn.completed":
			completed = true
			if ev.Usage != nil {
				result.Usage = &orch.Usage{
					Scope: orch.UsageTurnDelta, SeriesID: result.NativeHandle, InputTokens: ev.Usage.InputTokens,
					CachedTokens: ev.Usage.CachedInputTokens, OutputTokens: ev.Usage.OutputTokens, Complete: true,
					// No ContextTokens: these figures are the sum over the calls of the thread so far (the turn's for a start), not the context
					// of the last call (IMPL-072 A2); the run reads the turn alone and its last call from the rollout (turnUsage).
				}
			}
		case "error":
			// Stream notices such as reconnect attempts; only turn.failed or
			// a missing turn.completed fail the turn.
			lastError = orch.RedactImageData(ev.Message) // kept without image data: it reaches the operator log (D-156 point 6)
		case "turn.failed":
			detail := lastError
			if ev.Error != nil {
				detail = orch.RedactImageData(ev.Error.Message)
			}
			return ports.TurnResult{}, classify(&Error{Kind: "turn_failed", Detail: clip(detail, 300)}, detail)
		}
	}
	if !completed {
		return ports.TurnResult{}, classify(&Error{Kind: "incomplete_stream", Detail: clip(lastError, 300)}, lastError)
	}
	result.Output = json.RawMessage("null")
	if reads != nil && begun && scanner.Err() == nil {
		reads.Complete()
	}
	if text := strings.TrimSpace(result.RawText); json.Valid([]byte(text)) {
		result.Output = json.RawMessage(text)
	}
	return result, nil
}

// usageLimitMarker is the part every usage limit message of Codex shares, whichever apostrophe it is written with (OQ-34):
// "You’ve hit your usage limit." and its variants that name the plan, the credits or the time to try again. Codex exec
// sends the failure of a turn as text only, without its structured kind (usage_limit_reached), so the text is read; the
// marker comes from the messages of the release on the host (.artifacts/impl067-b5/work/b4-oq34).
const usageLimitMarker = "ve hit your usage limit"

// serverStatus matches the HTTP status of a server refusal in the lower-case terminal message of Codex: "unexpected status 529", "status:
// 503", "http 500".
var serverStatus = regexp.MustCompile(`\b(?:status|status code|http)\s*:?\s*5\d\d\b`)

// classify returns the typed failure of a turn from its terminal message: an overload or another server error first, returned as it is;
// then the usage limit of the login is a [ports.ProviderLimitError]
// without a reset time (Codex names the time in the local time of the computer, which is not read); a lost sign-in, a billing refusal and a
// connection failure are a [ports.ProviderFailure] of their kind. An overload or another server error, and any other message, is returned as
// it is, so it never moves the turn to another login.
func classify(cause *Error, message string) error {
	// Markers of the terminal refusals Codex exec writes as text only (D-192 item 3, 13), matched in lower case. A lost sign-in names the
	// refused token or asks to log in again; a billing refusal names the billing or the exhausted quota of the account; a connection failure
	// names the transport, never an HTTP status: an overload (529) or another server error is no reason to leave the login.
	signInMarkers := []string{"401 unauthorized", "unauthorized (401)", "unauthorized:", "token_expired", "refresh token", "refresh_token", "log in again", "please log in", "not logged in", "codex login"}
	billingMarkers := []string{"billing", "insufficient_quota", "exceeded your current quota", "payment required", "402 payment"}
	networkMarkers := []string{"stream disconnected before completion", "error sending request", "connection refused", "connection reset", "dns error", "failed to lookup address", "network is unreachable", "timed out"}
	// A server refusal is named by its HTTP status (a 5xx after "status", or a status with its reason phrase) or by its error code, never by
	// a bare number: "Retry after 529 seconds" in a usage limit is a limit (IMPL-087 r3 N04).
	serverMarkers := []string{"overloaded_error", "server_error", "500 internal server error", "502 bad gateway", "503 service unavailable", "504 gateway timeout"}
	lower := strings.ToLower(message)
	switch {
	case serverStatus.MatchString(lower) || containsAny(lower, serverMarkers):
		// The terminal HTTP status comes first (IMPL-087 r2 F03): an overload whose message also quotes the usage-limit phrase is still an
		// overload, never a limit of the login.
		return cause
	case strings.Contains(message, usageLimitMarker):
		return &ports.ProviderLimitError{Err: cause}
	case containsAny(lower, signInMarkers):
		return &ports.ProviderFailure{Kind: ports.ErrorKindAuthLost, Err: cause}
	case containsAny(lower, billingMarkers):
		return &ports.ProviderFailure{Kind: ports.ErrorKindBilling, Err: cause}
	case containsAny(lower, networkMarkers):
		return &ports.ProviderFailure{Kind: ports.ErrorKindProviderNetwork, Err: cause}
	}
	return cause
}

// containsAny reports whether s contains one of the markers.
func containsAny(s string, markers []string) bool {
	for _, m := range markers {
		if strings.Contains(s, m) {
			return true
		}
	}
	return false
}

func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n]
}

// TaskCLIHome is the CLI home a turn of a task session writes its native sessions into (IMPL-072 A1): the kept private home of an owner's login, or
// "" when the turn keeps none of its own (another login, an own key, a turn without the Work profile, which the host then reads from the journal of
// its session root).
func (e *Executor) TaskCLIHome(turn ports.Turn) string {
	if !e.cfg.OwnLogin || turn.ProviderAPIKey != "" || !turn.TaskSession || !filepath.IsAbs(turn.Home) {
		return ""
	}
	return filepath.Join(turn.Home, taskHomeName)
}

func turnOutputClass(raw []byte) (record, output bool) {
	var ev event
	if json.Unmarshal(raw, &ev) != nil {
		return false, false
	}
	switch ev.Type {
	case "thread.started", "turn.started", "turn.completed", "turn.failed":
		return true, false
	case "item.started", "item.updated", "item.completed":
		if ev.Item == nil {
			return true, false
		}
		switch ev.Item.Type {
		case "command_execution", "mcp_tool_call", "file_change", "web_search":
			return true, true
		case "agent_message":
			return true, strings.TrimSpace(ev.Item.Text) != ""
		}
		return true, false
	default:
		return false, false
	}
}

// ReportsWebSearch marks an executor that reports its search calls without their arguments.
func (*Executor) ReportsWebSearch() {}
