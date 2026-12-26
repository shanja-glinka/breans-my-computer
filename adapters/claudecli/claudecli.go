package claudecli

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/producttools"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/clisupport"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/hostworker/clipolicy"

	orch "github.com/shanja-glinka/agent-threads/services/main/internal/domain/orchestration"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/platform/processenv"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/platform/safefile"
)

// PinnedVersion is the newest CLI version whose help output this adapter was
// checked against; it is not a pin (D-172): any version inside the range of
// [clisupport.RangeOf] runs, a version outside it blocks the route instead of
// degrading, and the probe reports only checked versions as verified.
const PinnedVersion = clisupport.ClaudeChecked

// Config configures the adapter.
type Config struct {
	// ManagedVersion is set only for a verified installed personal copy.
	ManagedVersion string
	Bin            string // executable name or path, HOST_CLAUDE_BIN
	Runner         ports.ProcessRunner
	// ConfigDir is the principal's CLAUDE_CONFIG_DIR holding its CLI login;
	// empty uses the turn's isolated home.
	ConfigDir string
	// Bare runs with --bare: auth is strictly ANTHROPIC_API_KEY, OAuth and
	// keychain are never read (api_key principals and synthetic tests).
	Bare bool
	// Env is the base environment of every process of the adapter, the
	// probe included (PATH, locale, an api_key principal's key). Never
	// service keys.
	Env   []string
	Grace time.Duration
	// AllowVersion accepts a CLI version outside the supported range; only
	// synthetic tests set it.
	AllowVersion bool
	// OwnLogin is set only on a personal worker on its owner's computer
	// (IMPL-050 owner model 4): the CLI runs as the current user with the
	// owner's existing login, so the HOME and provider config directory of
	// Env win over the turn's session home and no principal home is chosen.
	OwnLogin bool
	// managed are the managed settings sources a profile turn must find free of hooks. The zero value
	// selects the host's locations; only tests set it (managed_settings.go).
	managed managedSettingsSources
}

// Executor runs Claude turns. Only the identity of a verified managed CLI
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
	return []string{"start", "resume", "cancel", "model", "effort", "json_schema", "usage", "system:system", "tools:none", "tools:product-read-v1", "mcp:per-job", "native-fallback:protected", "mcp:none"}
}

// Probe implements [ports.CLIExecutor]: `claude --version` and the binary
// digest. No model is called.
func (e *Executor) Probe(ctx context.Context) (ports.Capabilities, error) {
	bin, err := e.resolveExecutable()
	if err != nil {
		return ports.Capabilities{}, err
	}
	caps := ports.Capabilities{Executor: "claude", BinaryDigest: bin.Digest, Features: Features()}
	if err := ctx.Err(); err != nil {
		return ports.Capabilities{}, err
	}
	// Only a retained managed copy with the exact contents probed at startup
	// can reuse its version. Login and feature availability are always live.
	if known := e.managed.Load(); known != nil && *known == bin {
		caps.CLIVersion = e.cfg.ManagedVersion
	} else {
		out, err := e.cfg.Runner.Run(ctx, ports.Process{Executable: bin, Argv: []string{bin.Path, "--version"}, Env: e.env(ports.Turn{}), MaxOutput: 1 << 16, Grace: e.cfg.Grace})
		if err != nil {
			return ports.Capabilities{}, fmt.Errorf("claude --version: %w", err)
		}
		// The whole token before "(Claude Code)" is the version: a prerelease or build suffix is no stable version and is not
		// read as its numeric prefix (a line that does not fit leaves the version empty, which the range check refuses).
		if m := regexp.MustCompile(`(?:^|\s)([0-9A-Za-z][0-9A-Za-z.+-]*) \(Claude Code\)`).FindSubmatch(out); m != nil {
			caps.CLIVersion = string(m[1])
		}
		if e.cfg.OwnLogin && e.cfg.ManagedVersion != "" && caps.CLIVersion == e.cfg.ManagedVersion && bin.Digest != "" && bin.LauncherTarget == "" && bin.Path == e.cfg.Bin {
			e.managed.CompareAndSwap(nil, &bin)
		}
	}
	caps.VerifiedVersion = clisupport.Verified(clisupport.Claude, caps.CLIVersion)
	// The platform host and the owner's own computer run the versions inside the registry's range (D-172);
	// the own-computer words differ only in telling the owner what to do.
	if blocked := clisupport.Block(clisupport.Claude, caps.CLIVersion, e.cfg.OwnLogin); blocked != "" && !e.cfg.AllowVersion {
		caps.Blocked = blocked
	}
	if caps.Blocked == "" {
		caps.Login = e.LoginState(ctx)
	}
	return caps, nil
}

func (e *Executor) resolveExecutable() (ports.Binary, error) {
	bin, err := e.cfg.Runner.Resolve(e.cfg.Bin)
	if err != nil {
		return ports.Binary{}, err
	}
	if e.cfg.OwnLogin && clisupport.IsClaudeWorkExecutable(e.cfg.Bin) && !clisupport.IsClaudeWorkExecutable(bin.Path) {
		return ports.Binary{}, errors.New("claude-work must resolve to the selected profile launcher")
	}
	return bin, nil
}

func (e *Executor) env(turn ports.Turn) []string {
	env := append(append([]string{}, turn.Env...), e.cfg.Env...)
	if turn.Tools == "product-read-v1" && turn.NativeTools {
		env = append(env, "CLAUDE_CODE_SUBPROCESS_ENV_SCRUB=1")
	}
	dir := e.cfg.ConfigDir
	if turn.ProviderAPIKey != "" {
		// A user's own key (IMPL-050 D-B) runs in the turn's isolated config
		// dir, never beside a principal login, and only in this process. Other
		// Anthropic credentials of the base environment are dropped so they
		// cannot take precedence over the selected key.
		env = slices.DeleteFunc(env, func(kv string) bool {
			name, _, _ := strings.Cut(kv, "=")
			return name == "ANTHROPIC_AUTH_TOKEN" || name == "CLAUDE_CODE_OAUTH_TOKEN"
		})
		env = append(env, "ANTHROPIC_API_KEY="+turn.ProviderAPIKey, "CLAUDE_CONFIG_DIR="+filepath.Join(turn.Home, ".claude"))
		return processenv.Normalize(env)
	}
	if e.cfg.OwnLogin {
		return processenv.Normalize(env)
	}
	if turn.LoginBind == "claude" && turn.CLIHome != "" {
		// The login is the session copy in the attempt's CLI folder (no refresh token in it); HOME
		// is the session's home, never the principal folder (IMPL-059 B2b-2). The scrub is set on
		// every bound run (N7).
		if !slices.Contains(env, "CLAUDE_CODE_SUBPROCESS_ENV_SCRUB=1") {
			env = append(env, "CLAUDE_CODE_SUBPROCESS_ENV_SCRUB=1")
		}
		env = append(env, "HOME="+turn.Home, "CLAUDE_CONFIG_DIR="+turn.CLIHome)
		return processenv.Normalize(env)
	}
	if turn.CredentialHome != "" {
		dir = turn.CredentialHome
		env = append(env, "HOME="+turn.CredentialHome)
	}
	if dir == "" && turn.Home != "" {
		dir = filepath.Join(turn.Home, ".claude")
	}
	if dir != "" {
		env = append(env, "CLAUDE_CONFIG_DIR="+dir)
	}
	return processenv.Normalize(env)
}

// JournalMounts are the kept directories a login-bound Claude turn needs: the project journals
// (.claude/projects of the CLI folder), which the launcher binds into the attempt's CLI folder.
func JournalMounts(journal string) []string {
	if journal == "" {
		return nil
	}
	return []string{filepath.Join(journal, "projects")}
}

// Args builds the argv of one turn after the executable.
func Args(turn ports.Turn, systemPromptFile string, bare bool) []string {
	return turnArgs(turn, systemPromptFile, bare, false)
}

func turnArgs(turn ports.Turn, systemPromptFile string, bare, webSearch bool) []string {
	args := []string{"-p", "--output-format", "stream-json", "--verbose", "--tools", "", "--strict-mcp-config", "--permission-mode", "dontAsk"}
	if turn.ComputerHelpConfigFile != "" {
		// One file holds the host-owned servers (computer help, rich_check), so the CLI is given one --mcp-config.
		hostTools := hostOwnedAllowedTools(turn)
		if turn.AssistantMCPAddress != "" && turn.Tools == "none" || turn.Tools == producttools.FactsPolicy && turn.RichCheckAddress != "" {
			// Local Work uses the representative MCP without a folder or a shell.
			args[5] = "WebSearch"
			hostTools = append(hostTools, "WebSearch")
		}
		args = append(args, "--mcp-config", turn.ComputerHelpConfigFile, "--allowedTools", strings.Join(hostTools, ","))
	}
	if turn.Tools == "product-read-v1" {
		args = append(args, "--mcp-config", turn.MCPConfigFile, "--setting-sources", "", "--settings", turn.NativeSettingsFile)
		var native []string
		allowed := []string{"mcp__breans__*"}
		if turn.NativeTools {
			native = append(native, "Read", "Bash")
		}
		if webSearch {
			native = append(native, "WebSearch")
			allowed = append(allowed, "WebSearch")
		}
		args[5] = strings.Join(native, ",")
		if turn.ComputerHelpAddress != "" {
			allowed = append(allowed, "mcp__breans_computer__computer_help")
		}
		allowed = append(allowed, personalRoleAllowedTools(turn)...)
		args = append(args, "--allowedTools", strings.Join(allowed, ","))
	} else if turn.ProfileRequired {
		// The personal deny profile (D-92 item 8): the owner's setting sources are not loaded and every hook
		// is disabled by the profile file. --tools "" above leaves the turn no tool.
		args = append(args, "--setting-sources", "", "--settings", turn.NativeSettingsFile)
		if turn.PersonalRoleMCPAddress != "" {
			args = append(args, "--mcp-config", turn.MCPConfigFile, "--allowedTools", strings.Join(personalRoleAllowedTools(turn), ","))
		}
	}
	if bare {
		args = append(args, "--bare")
	}
	if turn.NoSessionPersistence() {
		// A turn that admits screenshots keeps no session file, a task session included: the file would keep every image the model was shown
		// (D-156 point 6; claude --no-session-persistence). Nothing resumes it; the next turn starts from its whole input.
		args = append(args, "--no-session-persistence")
	}
	if turn.Model != "" {
		args = append(args, "--model", turn.Model)
	}
	if turn.Effort != "" {
		args = append(args, "--effort", turn.Effort)
	}
	if systemPromptFile != "" {
		args = append(args, "--system-prompt-file", systemPromptFile)
		if turn.TaskSession && turn.Mode == ports.TurnResume {
			// Claude Code records the system prompt on the first request of a conversation and sends the record on every resume, even when the
			// launch passes other text (--system-prompt-snapshot on, the default; CLI 2.1.x). The system prompt of a task session is the layers above
			// the Work data, and the data is in the user messages of the session (IMPL-072; owner's finding P1 of 16 November); the snapshot is off for
			// a resumed turn so that it runs with the layers Core froze for this very turn, not with a copy of the first turn's.
			args = append(args, "--system-prompt-snapshot", "off")
		}
	}
	if len(turn.OutputSchema) > 0 {
		args = append(args, "--json-schema", string(turn.OutputSchema))
	}
	if turn.Mode == ports.TurnResume {
		args = append(args, "--resume", turn.NativeHandle)
	}
	if len(turn.Prepared) > 0 {
		// Attachments need content blocks, which only the streaming input
		// format carries.
		args = append(args, "--input-format", "stream-json")
	}
	return args
}

// Input is the stdin of a turn: the plain user prompt, or with attachments
// one stream-json user message whose content is the prompt with one status
// line per attachment, an image block per fetched image and a document
// block per fetched document (as the removed SDK path sent them).
func Input(turn ports.Turn) ([]byte, error) {
	if len(turn.Prepared) == 0 {
		return []byte(turn.UserPrompt), nil
	}
	notes := make([]string, 0, len(turn.Prepared))
	for _, p := range turn.Prepared {
		notes = append(notes, p.Note)
	}
	blocks := []map[string]any{{"type": "text", "text": turn.UserPrompt + "\n\n## Вложения\n" + strings.Join(notes, "\n")}}
	for _, p := range turn.Prepared {
		if p.ImagePath != "" {
			data, err := os.ReadFile(p.ImagePath)
			if err != nil {
				return nil, err
			}
			blocks = append(blocks, map[string]any{"type": "image", "source": map[string]string{
				"type": "base64", "media_type": p.ImageMIME, "data": base64.StdEncoding.EncodeToString(data),
			}})
		}
		if p.DocumentText != "" {
			blocks = append(blocks, map[string]any{"type": "document", "title": p.Name, "source": map[string]string{
				"type": "text", "media_type": "text/plain", "data": p.DocumentText,
			}})
		}
	}
	line, err := json.Marshal(map[string]any{"type": "user", "message": map[string]any{"role": "user", "content": blocks}})
	if err != nil {
		return nil, err
	}
	return append(line, '\n'), nil
}

// Run implements [ports.CLIExecutor].
func (e *Executor) Run(ctx context.Context, turn ports.Turn, events chan<- ports.TurnEvent) (ports.TurnResult, error) {
	if e.cfg.OwnLogin && clisupport.IsClaudeWorkExecutable(e.cfg.Bin) && turn.ProviderAPIKey != "" {
		return ports.TurnResult{}, errors.Join(ports.ErrNotStarted, errors.New("claude-work uses its own sign-in and cannot run a turn funded by an API key"))
	}
	if turn.WorkSkillMCPAddress != "" || turn.WorkSkillMCPToken != "" || len(turn.WorkSkillNames) != 0 {
		return ports.TurnResult{}, errors.Join(ports.ErrNotStarted, errors.New("native Work skills require a Work workspace profile"))
	}
	if err := ports.ValidatePersonalRoleTransport(turn); err != nil {
		return ports.TurnResult{}, errors.Join(ports.ErrNotStarted, err)
	}
	if err := ports.ValidateAssistantTransport(turn); err != nil {
		return ports.TurnResult{}, errors.Join(ports.ErrNotStarted, err)
	}
	if turn.PersonalRoleMCPAddress != "" && !turn.ProfileRequired && turn.Tools != "product-read-v1" {
		return ports.TurnResult{}, errors.Join(ports.ErrNotStarted, errors.New("personal role tools require the personal task profile"))
	}
	if turn.CrossPerson && turn.Mode == ports.TurnResume && turn.Tools != "product-read-v1" {
		// Another person's resume is refused without the catalogue: the deny profile applies to a fresh turn only (D-92 item 8).
		return ports.TurnResult{}, errors.Join(ports.ErrNotStarted, errors.New("cross-person resume requires the product catalogue"))
	}
	// The binary is resolved before any file is prepared or any managed setting is read: a missing CLI is reported first, as it
	// always was, and nothing is written for a turn that cannot start.
	bin, err := e.resolveExecutable()
	if err != nil {
		return ports.TurnResult{}, errors.Join(ports.ErrNotStarted, err)
	}
	search := clipolicy.WebSearchAllowed(ctx)
	if turn.Tools == "product-read-v1" {
		cleanup, err := prepareProductTools(&turn, search)
		if err != nil {
			return ports.TurnResult{}, errors.Join(ports.ErrNotStarted, err)
		}
		defer cleanup()
	} else if turn.ProfileRequired {
		cleanup, err := prepareProfile(ctx, &turn, e.managedSources())
		if err != nil {
			return ports.TurnResult{}, errors.Join(ports.ErrNotStarted, err)
		}
		defer cleanup()
	}
	if err := ports.ValidateTelegramTransport(turn); err != nil {
		return ports.TurnResult{}, errors.Join(ports.ErrNotStarted, err)
	}
	if (turn.ComputerHelpAddress != "" || turn.RichCheckAddress != "" || turn.AssistantMCPAddress != "" || turn.TelegramMCPAddress != "") && turn.Tools != "product-read-v1" {
		file, err := os.CreateTemp(turn.Home, ".breans-computer-help-*.json")
		if err != nil {
			return ports.TurnResult{}, err
		}
		path := file.Name()
		defer func() { _ = os.Remove(path) }()
		raw, _ := json.Marshal(map[string]any{"mcpServers": hostOwnedServers(turn)})
		_, writeErr := file.Write(raw)
		closeErr := file.Close()
		if err := errors.Join(writeErr, closeErr); err != nil {
			return ports.TurnResult{}, err
		}
		turn.ComputerHelpConfigFile = path
	}
	return e.runProcess(ctx, turn, events, bin, func(systemFile string) []string {
		args := turnArgs(turn, systemFile, e.cfg.Bare, search)
		if turn.NativeSettingsFile == "" {
			args = append(args, "--settings", noFilesSettings)
		}
		return args
	}, turn.Workdir, nil)
}

// processEnv is the environment of the CLI process: the turn's own, with extra added after it when there is any.
func (e *Executor) processEnv(turn ports.Turn, extra []string) []string {
	env := e.env(turn)
	if len(extra) == 0 {
		return env
	}
	return processenv.Normalize(append(env, extra...))
}

// runProcess writes the system prompt file, starts the resolved CLI bin with the argv build makes, in dir and with extraEnv
// added to the turn's environment, and parses its stream. It is the common end of Run and of [Executor.RunWorkspace]; the caller has
// prepared and will remove its own files. The system prompt file lives in the turn's own folder, never in dir.
func (e *Executor) runProcess(ctx context.Context, turn ports.Turn, events chan<- ports.TurnEvent, bin ports.Binary, build func(systemFile string) []string, dir string, extraEnv []string) (ports.TurnResult, error) {
	if turn.NoSessionPersistence() && turn.Mode == ports.TurnResume {
		// An image turn keeps no session and never goes on in one, in Run and in RunWorkspace: the session would take its screenshots (D-156 point 6).
		return ports.TurnResult{}, errors.Join(ports.ErrNotStarted, errors.New("a turn that admits images does not resume a native session"))
	}
	systemFile := ""
	if turn.SystemPrompt != "" {
		systemFile = filepath.Join(turn.Workdir, ".system-prompt.txt")
		if err := safefile.Write(systemFile, []byte(turn.SystemPrompt), 0o600); err != nil {
			return ports.TurnResult{}, errors.Join(ports.ErrNotStarted, err)
		}
	}
	if turn.Timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, turn.Timeout)
		defer cancel()
	}
	stdin, err := Input(turn)
	if err != nil {
		return ports.TurnResult{}, errors.Join(ports.ErrNotStarted, err)
	}
	var workspaceCLI ports.Binary
	if turn.WorkspaceProbeDigest != "" {
		workspaceCLI, err = e.workspaceProbeBinary()
		if err != nil || workspaceCLI.Digest != turn.WorkspaceProbeDigest || bin.Digest != turn.WorkspaceLauncherDigest ||
			(bin.LauncherTarget == "" && bin != workspaceCLI) {
			return ports.TurnResult{}, errors.Join(ports.ErrNotStarted, errors.New("the CLI used by the workspace probe changed"))
		}
	}
	started := time.Now()
	out, err := e.cfg.Runner.Run(ctx, ports.Process{
		Lifecycle: turn.Lifecycle, OutputClass: turnOutputClass,
		Executable:   bin,
		WorkspaceCLI: workspaceCLI,
		NativeTools:  turn.NativeTools,
		Principal:    turn.Principal,
		LoginBind:    turn.LoginBind,
		Journals:     JournalMounts(turn.Journal),
		LauncherTurn: turn.LauncherTurn,
		Assembled:    turn.Assembled,
		Argv:         append([]string{bin.Path}, build(systemFile)...), Env: e.processEnv(turn, extraEnv), Dir: dir,
		Stdin: stdin, MaxOutput: turn.ProcessOutputLimit(), ImageAllowance: turn.ImageAllowance(), ImageBytes: imageEcho, MaxRSSKB: turn.MaxRSSMB * 1024, Grace: e.cfg.Grace,
	})
	if err != nil {
		// A failed CLI still reports why on stdout (its own failure event):
		// that report leads, the exit status stays joined for its class.
		// A CLI that ended by itself without one assistant message never got
		// an answer: a refused login or start (no_send, the reservation
		// returns). A cancelled or timed-out run returns no output, which
		// proves nothing.
		var started error
		if ports.CLIExited(err) && !bytes.Contains(out, []byte(`"type":"assistant"`)) {
			started = ports.ErrNotStarted
		}
		if len(out) > 0 {
			if _, report := Parse(out, nil); report != nil {
				return ports.TurnResult{}, errors.Join(report, started, err, refusedBeforeWork(out))
			}
		}
		return ports.TurnResult{}, errors.Join(started, err)
	}
	result, err := parseTurn(out, events, turn.Tools == producttools.FactsPolicy, turn.HelperReads)
	if err != nil {
		if refused := refusedBeforeWork(out); refused != nil {
			err = errors.Join(err, refused)
		}
		return ports.TurnResult{}, err
	}
	result.DurationMS = time.Since(started).Milliseconds()
	if result.Model == "" {
		result.Model = turn.Model
	}
	if result.Usage != nil {
		result.Usage.Model = result.Model
	}
	return result, nil
}

// Error is a CLI-reported failure; Safe keeps provider text out of receipts.
// Error is a CLI-reported failure. Detail is the CLI's own message for
// operator logs; Safe keeps it out of receipts.
type Error struct{ Kind, Detail string }

func (e *Error) Error() string { return strings.TrimSpace("claude: " + e.Kind + " " + e.Detail) }

// Safe returns the diagnostic class only.
func (e *Error) Safe() string { return "claude_" + e.Kind }

type line struct {
	Type             string          `json:"type"`
	Subtype          string          `json:"subtype"`
	SessionID        string          `json:"session_id"`
	Model            string          `json:"model"`
	IsError          bool            `json:"is_error"`
	Result           string          `json:"result"`
	StructuredOutput json.RawMessage `json:"structured_output"`
	// Error is the error field of an assistant line, a word such as "authentication_failed". It is kept raw: a line of another
	// type may carry an object in this field, which must not make the whole line fail to decode.
	Error json.RawMessage `json:"error"`
	// Message is the message of an assistant line; its usage is the one of that call to the model (IMPL-072 A2).
	Message *struct {
		Content json.RawMessage `json:"content"`
		Usage   *struct {
			InputTokens              int64 `json:"input_tokens"`
			CacheReadInputTokens     int64 `json:"cache_read_input_tokens"`
			CacheCreationInputTokens int64 `json:"cache_creation_input_tokens"`
		} `json:"usage"`
	} `json:"message"`
	// RateLimitInfo is the state of the limit of the login a rate_limit_event line reports (OQ-34): the status, of which
	// "rejected" means the limit is used up, and the time of its reset in seconds since the epoch.
	RateLimitInfo *struct {
		Status   string   `json:"status"`
		ResetsAt *float64 `json:"resetsAt"`
	} `json:"rate_limit_info"`
	Usage *struct {
		InputTokens              int64 `json:"input_tokens"`
		OutputTokens             int64 `json:"output_tokens"`
		CacheReadInputTokens     int64 `json:"cache_read_input_tokens"`
		CacheCreationInputTokens int64 `json:"cache_creation_input_tokens"`
		CacheCreation            *struct {
			Ephemeral5m int64 `json:"ephemeral_5m_input_tokens"`
			Ephemeral1h int64 `json:"ephemeral_1h_input_tokens"`
		} `json:"cache_creation"`
	} `json:"usage"`
}

// Parse reads stream-json lines: system/init carries the session id and
// model, the final result line carries the answer, structured output and
// the usage of this invocation. total_cost_usd is session-cumulative and is
// never turned into a per-turn delta (UA-09), so it is not read.
// ReportedModel comes only from consistent explicit system/init.model values;
// Run's legacy Model fallback remains separate and is not runtime proof.
//
// A turn that fails after the CLI reported the limit of the login as rejected (a rate_limit_event whose status is
// "rejected", the last such event of the stream) fails as a [ports.ProviderLimitError] with the reset time of that event
// (OQ-34). The event is a structured line of the stream, so no text of the CLI is read to recognize the limit; a failure
// without it stays the failure of the CLI, and a turn that still succeeds is a success. An assistant line whose error names
// the lost login, the billing or the limit adds its kind to a failure of the turn (see assistantErrorKind); the same failure
// keeps the limit receipt of a rejected event.
func Parse(out []byte, events chan<- ports.TurnEvent) (ports.TurnResult, error) {
	return parseTurn(out, events, false, nil)
}

func parseTurn(out []byte, events chan<- ports.TurnEvent, facts bool, reads ports.HelperReads) (ports.TurnResult, error) {
	result := ports.TurnResult{Channel: "system"}
	done, initialized := false, false
	modelConflict := false
	// lastContext is the prompt of the newest call to the model the stream showed: what the context of the session holds at the end of the turn.
	var lastContext int64
	var limit *ports.ProviderLimitError
	// kind is the kind of the newest assistant line that names one (see assistantErrorKind); a failure of the turn carries it.
	var kind ports.ErrorKind
	failed := func(cause *Error) error {
		var err error = cause
		switch {
		case limit != nil:
			err = &ports.ProviderLimitError{ResetAt: limit.ResetAt, Err: cause}
		case kind == ports.ErrorKindRateLimit:
			err = &ports.ProviderLimitError{Err: cause}
		}
		if kind == ports.ErrorKindAuthLost || kind == ports.ErrorKindBilling {
			return &ports.ProviderFailure{Kind: kind, Err: err}
		}
		return err
	}
	scanner := bufio.NewScanner(bytes.NewReader(out))
	scanner.Buffer(make([]byte, 64<<10), 16<<20)
	for scanner.Scan() {
		raw := bytes.TrimSpace(scanner.Bytes())
		if len(raw) == 0 {
			continue
		}
		var l line
		if raw[0] != '{' || json.Unmarshal(raw, &l) != nil {
			if reads != nil {
				reads.Foreign()
			}
			continue
		}
		if reads != nil {
			initialized = initialized || l.Type == "system" && l.Subtype == "init"
			observeHelperLine(reads, l)
		}
		if l.Type == "assistant" && l.Message != nil {
			var blocks []struct{ Type, Name string }
			if json.Unmarshal(l.Message.Content, &blocks) == nil {
				for _, block := range blocks {
					if block.Type != "tool_use" && block.Type != "server_tool_use" {
						continue
					}
					switch block.Name {
					case "WebSearch", "web_search", "WebFetch", "web_fetch", "mcp__breans__read_page":
						result.WebChecked = true
						if facts && events != nil {
							events <- ports.TurnEvent{Type: "web_search"}
						}
					}
				}
			}
		}
		if events != nil {
			events <- ports.TurnEvent{Type: l.Type}
		}
		if l.SessionID != "" {
			result.NativeHandle = l.SessionID
		}
		if l.Type == "rate_limit_event" && l.RateLimitInfo != nil {
			// The newest state wins: a later allowed state means the limit no longer stands.
			limit = nil
			if l.RateLimitInfo.Status == "rejected" {
				limit = &ports.ProviderLimitError{}
				if l.RateLimitInfo.ResetsAt != nil {
					limit.ResetAt = ports.ResetFromUnix(*l.RateLimitInfo.ResetsAt)
				}
			}
			continue
		}
		if l.Type == "system" && l.Model != "" {
			result.Model = l.Model
			if l.Subtype != "init" {
				continue
			}
			if len(l.Model) > 256 || strings.ContainsAny(l.Model, "\r\n\x00") ||
				(result.ReportedModel != "" && result.ReportedModel != l.Model) {
				modelConflict = true
			}
			if !modelConflict {
				result.ReportedModel = l.Model
			} else {
				result.ReportedModel = ""
			}
		}
		if l.Type == "assistant" {
			if k := assistantErrorKind(l.Error); k != "" {
				kind = k
			} else if assistantOverloaded(l.Error) {
				// An overload (529) after a rejected limit is the newest state of the turn: it is no limit and no reason to leave the
				// login (D-192 item 3), so neither the earlier limit nor an earlier kind survives it.
				limit, kind = nil, ""
			}
		}
		if l.Type == "assistant" && l.Message != nil && l.Message.Usage != nil {
			if u := l.Message.Usage; u.InputTokens >= 0 && u.CacheReadInputTokens >= 0 && u.CacheCreationInputTokens >= 0 {
				lastContext = u.InputTokens + u.CacheReadInputTokens + u.CacheCreationInputTokens
			}
		}
		if l.Type != "result" {
			continue
		}
		if l.IsError || l.Subtype != "success" {
			// Without image data: the detail reaches the operator log (D-156 point 6).
			detail := orch.RedactImageData(l.Result)
			if len(detail) > 300 {
				detail = detail[:300]
			}
			return ports.TurnResult{}, failed(&Error{Kind: "result_" + strings.ReplaceAll(l.Subtype, " ", "_"), Detail: detail})
		}
		done = true
		result.RawText = l.Result
		result.Output = json.RawMessage("null")
		switch {
		case len(l.StructuredOutput) > 0 && string(l.StructuredOutput) != "null":
			result.Output = l.StructuredOutput
		case json.Valid([]byte(strings.TrimSpace(l.Result))):
			result.Output = json.RawMessage(strings.TrimSpace(l.Result))
		}
		if l.Usage != nil {
			u := &orch.Usage{
				Scope: orch.UsageTurnDelta, SeriesID: result.NativeHandle, InputTokens: l.Usage.InputTokens,
				CachedTokens: l.Usage.CacheReadInputTokens, CacheWriteTokens: l.Usage.CacheCreationInputTokens,
				OutputTokens: l.Usage.OutputTokens, Complete: true, ContextTokens: lastContext,
			}
			switch {
			case l.Usage.CacheCreation != nil:
				u.CacheWrite5mTokens, u.CacheWrite1hTokens = l.Usage.CacheCreation.Ephemeral5m, l.Usage.CacheCreation.Ephemeral1h
			case l.Usage.CacheCreationInputTokens > 0:
				// Without the split the tariff cannot price the writes.
				u.Complete = false
			}
			result.Usage = u
		}
	}
	if !done {
		return ports.TurnResult{}, failed(&Error{Kind: "incomplete_stream"})
	}
	if reads != nil && initialized && scanner.Err() == nil {
		reads.Complete()
	}
	return result, nil
}

// refusedBeforeWork returns [ports.ErrRefusedBeforeWork] when the stream of a failed turn holds only lines the adapter knows to carry no
// action: the start of the session, assistant messages without a tool call, the limit state and the result. A tool call or tool result
// (a user line), a line of a type the adapter does not know, a nonblank line that is not a JSON object, or an empty stream proves nothing,
// and it returns nil (D-192 item 13).
func refusedBeforeWork(out []byte) error {
	seen := false
	scanner := bufio.NewScanner(bytes.NewReader(out))
	scanner.Buffer(make([]byte, 64<<10), 16<<20)
	for scanner.Scan() {
		raw := bytes.TrimSpace(scanner.Bytes())
		if len(raw) == 0 {
			continue
		}
		if raw[0] != '{' {
			// A line the adapter cannot read may be the trace of anything the turn did: no proof.
			return nil
		}
		var l struct {
			Type    string `json:"type"`
			Message struct {
				Content []struct {
					Type string `json:"type"`
				} `json:"content"`
			} `json:"message"`
		}
		if json.Unmarshal(raw, &l) != nil {
			return nil
		}
		switch l.Type {
		case "system", "result", "rate_limit_event":
		case "assistant":
			for _, c := range l.Message.Content {
				if c.Type != "text" && c.Type != "thinking" && c.Type != "redacted_thinking" {
					return nil
				}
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

// assistantErrorKind maps the error field of an assistant line of the CLI to the kind the host acts on. The words of a lost
// login and of the billing name their kind; rate_limit is the limit of the login when no rate_limit_event reports it. The other
// words (overloaded, server_error, invalid_request, unknown, model_not_found) are ordinary failures, and a word the adapter does
// not know is no kind either; a value that is not a word is ignored.
func assistantErrorKind(raw json.RawMessage) ports.ErrorKind {
	// The table of words is shared with the reader of interactive session journals (clisupport.ClaudeErrorKind).
	switch clisupport.ClaudeErrorKind(assistantErrorWord(raw)) {
	case clisupport.RefusalNeedsLogin:
		return ports.ErrorKindAuthLost
	case clisupport.RefusalNeedsBilling:
		return ports.ErrorKindBilling
	case clisupport.RefusalLimited:
		return ports.ErrorKindRateLimit
	}
	return ""
}

// assistantOverloaded reports whether the error field of an assistant line names the provider's overload (HTTP 529).
func assistantOverloaded(raw json.RawMessage) bool {
	return assistantErrorWord(raw) == "overloaded"
}

// assistantErrorWord returns the word of the error field of an assistant line, "" when the field is missing or not a word.
func assistantErrorWord(raw json.RawMessage) string {
	var word string
	if len(raw) == 0 || json.Unmarshal(raw, &word) != nil {
		return ""
	}
	return word
}

// TaskCLIHome is the config directory a turn of a task session on the owner's own login writes its sessions into (IMPL-072 A1): CLAUDE_CONFIG_DIR of
// the environment the turn runs with, else .claude in its HOME; "" for every other turn, whose sessions the host reads from its session root.
func (e *Executor) TaskCLIHome(turn ports.Turn) string {
	if !e.cfg.OwnLogin || turn.ProviderAPIKey != "" || !turn.TaskSession {
		return ""
	}
	var dir, home string
	for _, kv := range e.env(turn) {
		name, value, _ := strings.Cut(kv, "=")
		switch name {
		case "CLAUDE_CONFIG_DIR":
			dir = value
		case "HOME":
			home = value
		}
	}
	if dir == "" && home != "" {
		dir = filepath.Join(home, ".claude")
	}
	if !filepath.IsAbs(dir) {
		return ""
	}
	return dir
}

func turnOutputClass(raw []byte) (record, output bool) {
	var ev struct {
		Type    string `json:"type"`
		IsError bool   `json:"is_error"`
		Result  string `json:"result"`
		Message *struct {
			Content []struct {
				Type string `json:"type"`
				Text string `json:"text"`
			} `json:"content"`
		} `json:"message"`
	}
	if json.Unmarshal(raw, &ev) != nil {
		return false, false
	}
	switch ev.Type {
	case "system", "user", "result", "rate_limit_event":
		return true, ev.Type == "result" && !ev.IsError && strings.TrimSpace(ev.Result) != ""
	case "assistant":
		if ev.Message != nil {
			for _, block := range ev.Message.Content {
				if block.Type == "tool_use" || (block.Type == "text" && strings.TrimSpace(block.Text) != "") {
					return true, true
				}
			}
		}
		return true, false
	default:
		return false, false
	}
}

// ReportsWebSearch marks an executor that reports its search calls without their arguments.
func (*Executor) ReportsWebSearch() {}
