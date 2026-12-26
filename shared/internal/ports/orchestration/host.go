package orchestration

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/clisupport"
	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/producttools"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"

	orch "github.com/shanja-glinka/agent-threads/services/main/internal/domain/orchestration"
	orchv1 "github.com/shanja-glinka/agent-threads/services/main/internal/wire/orchv1"
)

// TurnMode starts a new native session or resumes the bound one.
type TurnMode string

// Turn modes.
const (
	TurnStart  TurnMode = "start"
	TurnResume TurnMode = "resume"
)

// Turn is one provider CLI turn. Workdir and Home are isolated per session
// binding; Env is the complete explicit environment of the CLI and never
// contains database URLs or service keys.
type Turn struct {
	// Lifecycle observes the subprocess and its first meaningful output when requested by the host.
	Lifecycle *TurnLifecycle
	// WorkspaceProbeDigest pins the executable that passed the workspace canaries.
	WorkspaceProbeDigest string
	// WorkspaceLauncherDigest pins the launcher associated with the workspace canaries.
	WorkspaceLauncherDigest string
	// Ephemeral requires a fresh CLI that never persists its session, even without image tools.
	Ephemeral bool
	// ComputerHelpAddress and ComputerHelpToken declare a separate host-owned signal server.
	ComputerHelpAddress, ComputerHelpToken string
	// HelperPages enables page_look on the helper's private computer server.
	HelperPages bool
	// HelperReads receives only the tool evidence of a computer task, before its result is sealed.
	HelperReads HelperReads
	// RichCheckAddress and RichCheckToken declare the host-owned loopback server of a turn whose policy is
	// [producttools.RichCheckPolicy]: the one tool rich_check and no product read (D-183 item 5). Both are empty for every other turn.
	RichCheckAddress, RichCheckToken string
	// ComputerHelpConfigFile is a host-local private declaration of the host-owned servers (computer help, rich_check) for
	// non-catalogue Claude turns: one file for both, so the CLI is given one --mcp-config.
	ComputerHelpConfigFile string
	// TaskSession marks a turn of the session of a task (IMPL-072 A1, D-148): its CLI home and native sessions are kept for the next turn of the task.
	TaskSession bool
	// Tools, MCPAddress and MCPToken configure only this job's native tool loop.
	Tools                             string
	NativeTools                       bool
	MCPConfigFile, NativeSettingsFile string
	MCPAddress, MCPToken              string
	// WorkSkillMCPAddress and WorkSkillMCPToken configure the fixed, attempt-scoped participant skill server. They are empty
	// for every non-Work turn and never appear in model tool arguments.
	WorkSkillMCPAddress, WorkSkillMCPToken string
	// WorkSkillNames is the exact catalog selected by Work admission; the CLI adapter offers no additional Work tools beside it except
	// rich_check, the check of the look of a message, which the same server offers outside the catalog (D-183 item 5).
	WorkSkillNames []string
	// WorkToolImages is set by the host, before the session of the turn is decided, when this Work attempt can return an image to the model:
	// a role tool of the attempt declares the PNG result (the work core says so when the binding is opened) while the live core returns typed
	// images, or the participant server serves the files of the Work and a participant may read one as an image. A Work turn that cannot is a
	// text turn, and the host drops any image a Work tool returns to it.
	WorkToolImages bool
	// PersonalRoleMCPAddress and PersonalRoleMCPToken configure a role-only server for this personal Messenger turn.
	// PersonalRoleTools is the exact task-frozen tool catalog; it carries no Work identity or Work tools.
	PersonalRoleMCPAddress, PersonalRoleMCPToken string
	PersonalRoleTools                            []orchv1.PersonalRoleTool
	// AssistantMCPAddress and AssistantMCPToken configure the attempt-scoped loopback server of a local assistant turn, and AssistantTools is
	// the exact list of its representative actions. All three are empty for every other turn.
	AssistantMCPAddress, AssistantMCPToken string
	AssistantTools                         []string
	// TelegramMCPAddress and TelegramMCPToken configure the attempt-scoped loopback Telegram tool server of a personal Work turn, and
	// TelegramTools is the exact list of its tools. All three are empty for every other turn.
	TelegramMCPAddress, TelegramMCPToken string
	TelegramTools                        []string
	// ComputerUseCommand is the host's lease-aware Codex Computer Use bridge, given to a turn whose role may control
	// that computer (D-155, D-187 item 7): the model sees and operates apps through it beside the role's desktop tools. Empty for every other turn.
	ComputerUseCommand string
	// ToolDenyPaths identifies the CLI's actual auth homes for its product profile.
	// It contains paths only; model tools cannot read these directories.
	ToolDenyPaths []string
	// ProfileRequired marks a run that must use the personal deny profile of its CLI (D-92 item 8): a
	// cross-person run, or an owner's own run without the catalogue on a personal machine. The adapter
	// applies the profile to every such turn; a catalogue turn already carries its product profile.
	ProfileRequired bool
	// CrossPerson marks another person's run on a personal machine. Its resume without the catalogue
	// is refused, because the deny profile is applied only to a fresh turn.
	CrossPerson  bool
	Mode         TurnMode
	NativeHandle string
	SystemPrompt string
	UserPrompt   string
	// ImagePrompt is the exact current human request admitted by the product for image generation.
	ImagePrompt   string
	OutputSchema  json.RawMessage
	Model, Effort string
	Workdir, Home string
	// CredentialHome is the principal's persistent login folder (D-92 item 9): the CLI's
	// own home. It is kept apart from the session workspace and is never snapshotted.
	CredentialHome string
	// Principal names the principal whose login folder CredentialHome is (D-92 item 9).
	Principal string
	// LoginBind names the provider whose login the launcher binds into the run as one file
	// (IMPL-059 B2b; "codex", or "claude" with a session copy of the login). It replaces
	// CredentialHome for that provider: HOME is the session home Home and CODEX_HOME or
	// CLAUDE_CONFIG_DIR is CLIHome, never the principal folder.
	LoginBind string
	// CLIHome is the CLI folder of one attempt (SESSIONS/<binding>/attempts/<turn>/cli) that the
	// host made through the launcher, seeded and removes after the turn; set with LoginBind.
	CLIHome string
	// Journal is SESSIONS/<binding>/journal: the part of the CLI's state that survives between
	// the turns of one binding (rollouts in sessions, the thread database in codex-state).
	Journal string
	// LauncherTurn is the launcher turn id of the model run of this attempt
	// ([orch.LauncherTurn]); empty leaves the launcher a random one. Only the turn's own
	// model run gets it (IMPL-059 B7).
	LauncherTurn string
	// Assembled, when set, is called once the launcher command of the model run is built and
	// before anything is spawned; an error means nothing was started. The host journal records
	// that the turn can be proven here. A run without a launcher never calls it.
	Assembled func() error
	// ProviderAPIKey is a user's own provider key revealed for this attempt
	// only (IMPL-050 D-B). The adapter puts it into this CLI process's
	// environment and ignores principal auth homes; it is never written to a
	// file, argv, receipt or log.
	ProviderAPIKey string
	Env            []string
	Attachments    []Attachment
	// Prepared are the attachments as the host fetched them for this turn,
	// in order; each carries the status line the model must see.
	Prepared       []PreparedAttachment
	Timeout        time.Duration
	MaxOutputBytes int
	MaxRSSMB       int
}

// PreparedAttachment is one attachment ready for a CLI: the Russian status
// line naming the file and how much of it arrived, and the content when it
// was fetched — an image file in the turn workdir or a document's text.
type PreparedAttachment struct {
	Name         string
	Note         string
	ImagePath    string
	ImageMIME    string
	DocumentText string
}

// AttachmentFetcher reads one attachment's content from Core's private
// fetch route (X-Attachment-Fetch-Key plus the signed URL). It returns an
// error for any non-2xx answer or a body over limit bytes.
type AttachmentFetcher interface {
	Fetch(ctx context.Context, url string, limit int64) ([]byte, error)
}

// TurnEvent is one progress event parsed from the CLI stream.
type TurnEvent struct {
	Type string          `json:"type"`
	Body json.RawMessage `json:"body,omitempty"`
}

// TurnResult is the parsed outcome of one turn. Output is the structured
// answer or null when the text is not valid JSON; Continuation is
// "reconstructed" when a resume was not possible.
type TurnResult struct {
	Output       json.RawMessage `json:"output"`
	RawText      string          `json:"rawText"`
	NativeHandle string          `json:"nativeHandle,omitempty"`
	Model        string          `json:"model,omitempty"`
	// ReportedModel is explicit parsed runtime evidence, never a requested fallback.
	ReportedModel string      `json:"reportedModel,omitempty"`
	Continuation  string      `json:"continuation,omitempty"`
	Channel       string      `json:"channel,omitempty"`
	DurationMS    int64       `json:"durationMs"`
	Usage         *orch.Usage `json:"usage,omitempty"`
	// Files are the files a helper of a computer task left for the owner, named by the computer itself and never by the model's
	// output (IMPL-085): the Messenger result takes them in place of any "files" of the output.
	Files json.RawMessage `json:"files,omitempty"`
	// Facts is what the turn read on the public web and the quotes it proved there, written by the host itself and never by the model's
	// output (D-261); nil for a turn under any policy but [producttools.FactsPolicy].
	Facts *producttools.FactsReport `json:"facts,omitempty"`
	// WebChecked records a public search or page read observed by the executor during this turn.
	WebChecked bool `json:"webChecked,omitempty"`
	// GeneratedImage is a bounded JPEG returned by the admitted native provider image request.
	GeneratedImage []byte `json:"generatedImage,omitempty"`
}

// Capabilities is what a pinned CLI supports, from its capability matrix.
// Blocked is non-empty when the installed CLI does not match the matrix;
// the route is then refused, never degraded (spec 02 §10).
type Capabilities struct {
	Executor     string   `json:"executor"`
	CLIVersion   string   `json:"cliVersion"`
	BinaryDigest string   `json:"binaryDigest"`
	Features     []string `json:"features"`
	Blocked      string   `json:"blocked,omitempty"`
	// VerifiedVersion is the adapter's pinned CLI version the capability
	// matrix was checked against; CLIVersion may be newer on a personal worker.
	VerifiedVersion string `json:"verifiedVersion,omitempty"`
	// Login is what the probe of an owner's own computer found about the CLI's sign-in by local files only, never starting
	// the CLI, calling a model or reading a secret store (IMPL-077 G11, D-165 item 2): [LoginPresent], [LoginMissing] or
	// [LoginUnchecked]; empty on a platform host. It never travels on the wire.
	Login string `json:"-"`
}

// Sign-in states of [Capabilities.Login].
const (
	// LoginPresent means the local sign-in file exists, or a token is in the environment.
	LoginPresent = "present"
	// LoginMissing means the sign-in is provably absent: the file the CLI would use does not exist.
	LoginMissing = "missing"
	// LoginUnchecked means the sign-in lives where the check may not look (the macOS Keychain, a keyring) or the check
	// did not finish in time.
	LoginUnchecked = "unchecked"
)

// LoginChecker is an executor of an owner's own computer that can tell its sign-in state again without a probe (the
// host re-reads it between registrations, so a sign-in or sign-out made in the terminal shows without a restart).
type LoginChecker interface {
	LoginState(ctx context.Context) string
}

// ErrNotStarted proves that the CLI process was never started for a turn,
// so the attempt is unsent (no_send).
var ErrNotStarted = errors.New("provider CLI not started")

// CLIExited reports whether err carries the exit status of a CLI that ended by itself. Only then is
// the stdout returned with it the whole output of the run, and only then may an adapter read from
// that output that the turn never began. A run that was cancelled, timed out, overflowed or whose
// cleanup failed returns no output at all: its silence proves nothing, and the attempt may have
// been sent (IMPL-060: a worker restart reported a running turn as no_send).
func CLIExited(err error) bool {
	var exit interface{ ExitCode() int }
	return errors.As(err, &exit)
}

// ErrCredentialVersion proves that no matching candidate or active generation exists.
var ErrCredentialVersion = errors.New("credential generation mismatch")

// ErrCredentialRecovery means CLI termination is unknown. The CLI may still be
// running in the principal's login folder, so the turn must not be reported finished.
var ErrCredentialRecovery = errors.New("credential cleanup not proven")

// RecoveryError is [ErrCredentialRecovery] that names the launcher unit whose stop is not
// proven. The host keeps the name in a durable recovery hold of the principal and asks
// the launcher for the proof again (D-92 item 9); until it has it, the principal's folder
// takes no turn, session, activation or probe.
type RecoveryError struct {
	// Turn is the launcher turn (unit) id whose completion proof was refused.
	Turn string
}

// Error implements error.
func (e *RecoveryError) Error() string { return ErrCredentialRecovery.Error() }

// Is reports that a RecoveryError is an [ErrCredentialRecovery].
func (e *RecoveryError) Is(target error) bool { return target == ErrCredentialRecovery }

// UnprovenTurns lists the launcher turn ids that an error chain reports as unproven,
// without duplicates, in the order they are found. It walks the chain itself, joined
// errors included: errors.As would report only the first unit.
//
//nolint:errorlint // the type switch is the walk over wrapped and joined errors
func UnprovenTurns(err error) []string {
	var turns []string
	var walk func(error)
	walk = func(e error) {
		switch x := e.(type) {
		case nil:
		case *RecoveryError:
			if x.Turn != "" && !slices.Contains(turns, x.Turn) {
				turns = append(turns, x.Turn)
			}
		case interface{ Unwrap() []error }:
			for _, inner := range x.Unwrap() {
				walk(inner)
			}
		case interface{ Unwrap() error }:
			walk(x.Unwrap())
		}
	}
	walk(err)
	return turns
}

// CLIExecutor runs one turn of a pinned provider CLI under the host
// supervisor. Probe never calls a model. Run returns [ErrNotStarted] only
// when no process was spawned; any later failure means a possible send.
type CLIExecutor interface {
	Probe(ctx context.Context) (Capabilities, error)
	Run(ctx context.Context, turn Turn, events chan<- TurnEvent) (TurnResult, error)
}

// NativeImageExecutor reuses the already-selected provider login to generate an image for a reserved Work message.
type NativeImageExecutor interface {
	GenerateNativeImage(context.Context, Turn, string) (TurnResult, error)
}

// NativeImageFeature is the host capability earned by a checked native image CLI route.
const NativeImageFeature = "native-image:v1"

// TurnLifecycle observes a CLI turn without consuming its progress or output.
type TurnLifecycle struct {
	Started     func()
	FirstOutput func()
}

// Process is one supervised command: argv without a shell, explicit
// environment and working directory, stdin bytes and resource limits.
type Process struct {
	// Lifecycle observes process start and meaningful stdout lines. OutputClass identifies a
	// provider record and whether it is meaningful output, without forwarding the line.
	Lifecycle   *TurnLifecycle
	OutputClass func([]byte) (record, output bool)
	// Executable carries the resolved identity when the caller pinned a binary.
	Executable Binary
	// WorkspaceCLI pins the exact CLI used for a workspace canary or an admitted workspace turn.
	WorkspaceCLI Binary
	// NativeTools requires the protected per-turn launcher; personal unsandboxed paths refuse it.
	NativeTools bool
	// ToolTokenFile is a private interactive MCP payload, accepted only by the session wrapper.
	ToolTokenFile string
	// Principal names the principal whose login folder the run takes as its CLI home; the
	// launcher refuses a folder that is not that principal's (D-92 item 9).
	Principal string
	// LoginBind and Journals are those of the [Turn]: the launcher call carries
	// --login-bind <provider> and one --journal per kept directory (IMPL-059 B2b).
	LoginBind string
	Journals  []string
	// LauncherTurn and Assembled are those of the [Turn] this process is the model run of; the
	// launcher runs it as that unit and calls Assembled once its command is built, before the
	// spawn. Every other process leaves them empty and gets a random unit id.
	LauncherTurn string
	Assembled    func() error
	Argv         []string
	Env          []string
	Dir          string
	Stdin        []byte
	MaxOutput    int
	// MaxLineBytes bounds one output line of an interactive session (zero: the runner's default, 256 KiB).
	MaxLineBytes int
	MaxRSSKB     int
	Grace        time.Duration
	// ImageAllowance and ImageBytes charge the image echoes of the CLI stream apart from MaxOutput: ImageBytes reports, for one complete
	// stdout line, how many of its bytes are image data a tool of this turn returned (0 for any other line), and those bytes count against
	// ImageAllowance instead of MaxOutput. Both are zero for a turn that admits no image; stderr is never charged this way.
	ImageAllowance int
	ImageBytes     func(line []byte) int
}

// Binary is a resolved executable and the sha256 of its file, which pins
// the CLI a host announced (§5.4).
type Binary struct {
	Path   string
	Digest string
	// LauncherTarget is the canonical file for a launcher whose selected name must be preserved.
	LauncherTarget string
}

// ProcessRunner resolves executables and runs one process group to
// completion, returning its stdout. Cancelling ctx sends TERM, then KILL
// after Grace, to the whole group. [ErrNotStarted] means the executable
// could not be started. A CLI that ended by itself returns its stdout with an
// error carrying its exit status ([CLIExited]); a cancelled, timed-out or
// otherwise ended run returns no output.
type ProcessRunner interface {
	Resolve(executable string) (Binary, error)
	Run(ctx context.Context, p Process) ([]byte, error)
}

// ProgramStatus is the state of the personal program's automatic update, sent with every registration and poll (IMPL-059
// B15c). State is one of current, pending, deferred, disabled or failed; Reason is a short code of a closed list, empty
// when nothing needs explaining; Since is when the state last changed. The Orchestrator stores it in B15d.
type ProgramStatus struct {
	// CLI reports the managed copy or a bounded PATH fallback reason for each executor (D-152).
	// Desktop reports the independently checked managed desktop capabilities (D-155).
	Desktop *clisupport.DesktopState `json:"desktop,omitempty"`
	CLI     []clisupport.CopyStatus  `json:"cli,omitempty"`
	// Providers are the reasons the host gave for executors it does not announce (IMPL-077 G11).
	Providers []clisupport.ProviderIssue `json:"providers,omitempty"`
	// Logins are the provider logins of the program (IMPL-084 D-192), decoded by the receiving use case.
	Logins wire.ProviderLogins `json:"logins,omitempty"`
	// LoginsFault is the rule a logins field broke when the receiving adapter could not read it and dropped it (IMPL-087 r2 item 14), so
	// that the use case says so in its log; empty otherwise. It never travels.
	LoginsFault string    `json:"-"`
	State       string    `json:"state"`
	Reason      string    `json:"reason,omitempty"`
	Since       time.Time `json:"since"`
}

// HostLink is the host worker's client of the Orchestrator host protocol.
// Heartbeat and Dispatching return [orch.ErrStaleFence] when the fence no
// longer owns the attempt; the host must then stop without sending.
type HostLink interface {
	Register(ctx context.Context, r HostRegistration) (result RegistrationResult, lease, pollTimeout time.Duration, err error)
	Poll(ctx context.Context) (Envelope, bool, error)
	Heartbeat(ctx context.Context, attemptID string, fence int64) (cancel bool, err error)
	Dispatching(ctx context.Context, attemptID string, fence int64) error
	Receipts(ctx context.Context, attemptID string, receipts []orch.Receipt) error
	// PollCommands claims queued control commands of the host (SM-A11).
	PollCommands(ctx context.Context) ([]HostCommand, error)
	// UpdateCommand reports the state of a command the host executes.
	UpdateCommand(ctx context.Context, id string, u HostCommandUpdate) error
}

// CredentialStore is the host-side owner of principal credential material
// (SM-A12): it reports the semantic version of the active credential of a
// principal and never returns the material itself.
type CredentialStore interface {
	// Version reports active semantic identity; "" means none is present.
	Version(ctx context.Context, principalID string) (string, error)
}

// CommandReporter stores a host's report about a command it executes; a
// work session input reports its progress and answer this way after its
// handler returned (and after a restart of the host worker).
type CommandReporter interface {
	UpdateCommand(ctx context.Context, id string, u HostCommandUpdate) error
}

// CommandHandler executes one host command and reports its progress
// through report; the last report is terminal (completed, failed,
// cancelled) or the command stays unknown.
type CommandHandler interface {
	Handle(ctx context.Context, cmd HostCommand, report func(HostCommandUpdate))
}

// Session is one interactive supervised process (SM-A11 step 3): bounded
// line output, stdin for the one-time answers of a login flow, observable
// exit. It never becomes a terminal for a user.
type Session interface {
	// Lines delivers stdout lines until the process exits; the channel is
	// closed afterwards. Output above the bound ends the process.
	Lines() <-chan string
	// Write sends one line to stdin.
	Write(line string) error
	// Wait returns when the process exited; an error names the exit class.
	Wait() error
	// Kill ends the process group now.
	Kill()
}

// SessionDeadlineWriter is the optional protected stdin of a supervised session.
// WriteLineUntil counts the delimiter and must never fall back to an unbounded write.
type SessionDeadlineWriter interface {
	SupportsWriteDeadline() bool
	WriteLineUntil(string, time.Time) (int, error)
}

// SessionFinalizer proves the isolated CLI cgroup stopped. It is called after Kill
// or Wait; unknown completion fails closed.
type SessionFinalizer interface {
	Finalize() error
}

// SessionRunner starts interactive processes; the host worker's process
// runner implements it next to [ProcessRunner].
type SessionRunner interface {
	Start(ctx context.Context, p Process) (Session, error)
}

// CommandLoginInput carries the browser authorization result back to the waiting
// official CLI, beyond [CommandLoginStart].
const CommandLoginInput = "login_input"

// LoginChallenge is what a login session shows the requesting operator:
// the provider URL of the official CLI (SM-A11 step 4).
type LoginChallenge struct {
	VerificationURL string    `json:"verificationUrl"`
	UserCode        string    `json:"userCode,omitempty"`
	ExpiresAt       time.Time `json:"expiresAt"`
	// NeedsInput asks the operator to paste the provider result (Codex URL or Claude authorization code).
	NeedsInput bool `json:"needsInput,omitempty"`
}

// LoginResult is the safe outcome of a completed login: the candidate
// credential version and a masked account label; never the material.
type LoginResult struct {
	CandidateVersion string `json:"candidateVersion"`
	AccountLabel     string `json:"accountLabel,omitempty"`
	// Verified is true only when the CLI confirmed the account in the
	// candidate context; a local file alone is "present, not verified".
	Verified bool `json:"verified"`
}

// LoginFlow is the provider-specific login adapter of one principal
// (Codex app-server browser flow, Claude auth login).
type LoginFlow interface {
	// Login runs the official CLI login in home. challenge is called once
	// the CLI produced its URL; input delivers browser callback URLs or provider authorization codes
	// (closed when none will come). It returns the safe result.
	Login(ctx context.Context, home string, challenge func(LoginChallenge), input <-chan string) (LoginResult, error)
}

// TaskCLIHomeSource is a CLI executor that names the CLI home a turn of a task session writes its native sessions into (IMPL-072 A1): "" when the turn
// keeps none of its own, and the host then reads the journal of its session root.
type TaskCLIHomeSource interface {
	TaskCLIHome(turn Turn) string
}
