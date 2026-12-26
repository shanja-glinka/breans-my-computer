package clisupport

import (
	"slices"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
)

// Reasons a personal host gives for an executor it does not announce (IMPL-077 G11, D-165 item 2): a closed list of words,
// never a path, a command output or a credential.
const (
	// IssueCLIMissing means the CLI binary was not found on the computer.
	IssueCLIMissing = "cli_missing"
	// IssueVersionUnsupported means the CLI version is outside the registry (D-152); the program installs its own copy.
	IssueVersionUnsupported = "version_unsupported"
	// IssueNoLogin means the CLI has no sign-in on the computer.
	IssueNoLogin = "no_login"
	// IssueProbeFailed means the CLI did not answer its version probe.
	IssueProbeFailed = "probe_failed"
	// IssueLoginUnchecked means the sign-in could not be checked without touching a secret store (the macOS Keychain, a
	// keyring) or within the time bound. An announced provider may still be tried; it is not a confirmed readiness, and the
	// owner sees that the sign-in was not checked.
	IssueLoginUnchecked = "login_unchecked"
	// IssueInstalling means the program is installing its own checked copy of the CLI in the background (D-173 item 7): the
	// computer is on the line, the provider is not announced yet and becomes ready by itself when the copy is installed. The
	// report may carry the percent downloaded.
	IssueInstalling = "installing"
	// IssueInstallFailed means the last install of the checked copy failed; the program tries again later with a growing pause.
	IssueInstallFailed = "install_failed"
)

// ProviderIssue is why a personal host does not announce one executor of its set.
type ProviderIssue struct {
	// Executor names the provider CLI.
	Executor string `json:"executor"`
	// Reason is one word of the closed list (IssueCLIMissing, IssueVersionUnsupported, IssueNoLogin, IssueProbeFailed).
	Reason string `json:"reason"`
	// Progress is the percent of the package downloaded (1-99) while the reason is IssueInstalling; 0 when unknown or not
	// installing.
	Progress int `json:"progress,omitempty"`
	// Install is where the install of the program's own copy stands (IssueInstalling or IssueInstallFailed) while the reason is a
	// sign-in one (IssueNoLogin, IssueLoginUnchecked): the owner's CLI runs the turns meanwhile (D-181), and the install must not hide
	// that it has no sign-in. Empty otherwise: the install is then the reason itself.
	Install string `json:"install,omitempty"`
	// Using is the version of the CLI that the owner installed on the computer, which runs the turns for now because the
	// program's own copy is not installed yet (D-181); "" when the own copy is used or nothing runs. It is set only while the
	// copy is being installed or failed to be (Install, or the reason itself), and the version is inside the supported range of the
	// executor.
	Using string `json:"using,omitempty"`
	// Failure is why the last install of the own copy failed, one word of the closed list of the Cause constants; set only
	// while that install failed.
	Failure string `json:"failure,omitempty"`
}

// The causes of a failed install of the program's own CLI copy (D-181 item 4): a closed list of words, never a path or an error text.
const (
	// CauseStall means the package download stopped delivering data.
	CauseStall = "stall"
	// CauseDownload means the package could not be downloaded.
	CauseDownload = "download"
	// CauseIntegrity means the checksum of the package did not match the signed list.
	CauseIntegrity = "integrity"
	// CauseArchive means the archive was damaged or unsafe.
	CauseArchive = "archive"
	// CauseDamaged means an installed copy was damaged or held a link.
	CauseDamaged = "damaged"
	// CauseTrust means the signed list of the release could not be verified.
	CauseTrust = "trust"
	// CauseBusy means another process was installing a CLI.
	CauseBusy = "busy"
	// CauseOther means any other cause.
	CauseOther = "other"
)

// ValidCause reports whether word is a cause of the closed list.
func ValidCause(word string) bool {
	switch word {
	case CauseStall, CauseDownload, CauseIntegrity, CauseArchive, CauseDamaged, CauseTrust, CauseBusy, CauseOther:
		return true
	}
	return false
}

// ManualInstallCommand is the command the owner runs by hand to install the CLI of executor: npm installs the newest stable version
// of the supported range of the registry (D-172), the same choice a release build makes. The range is quoted for the shell.
func ManualInstallCommand(executor string) string {
	pkg := "@openai/codex"
	if executor == Claude {
		pkg = "@anthropic-ai/claude-code"
	}
	return "npm install -g '" + pkg + "@" + RangeOf(executor).Spec() + "'"
}

// installState is where the install of the own copy stands for this issue: the install word kept apart from a sign-in reason, or the
// reason itself when it is the install; empty when there is none.
func (i ProviderIssue) installState() string {
	if i.Install != "" {
		return i.Install
	}
	if i.Reason == IssueInstalling || i.Reason == IssueInstallFailed {
		return i.Reason
	}
	return ""
}

// ValidIssues accepts at most one known reason per known executor. A reader drops an invalid list as a whole and keeps the
// rest of the program report: the issues only explain, they never admit work.
func ValidIssues(issues []ProviderIssue) bool {
	if len(issues) > len(wire.RuntimeExecutors()) {
		return false
	}
	seen := map[string]bool{}
	for _, i := range issues {
		if wire.APIExecutor(i.Executor) {
			if i.Install != "" || i.Using != "" || i.Failure != "" || i.Progress != 0 || (i.Reason != IssueNoLogin && i.Reason != IssueProbeFailed) {
				return false
			}
		} else if Install(i.Executor) == "" {
			return false
		}
		if seen[i.Executor] || !validIssue(i.Reason) || i.Progress < 0 || i.Progress > 100 || (i.Progress != 0 && i.installState() != IssueInstalling) {
			return false
		}
		if i.Install != "" && ((i.Install != IssueInstalling && i.Install != IssueInstallFailed) || (i.Reason != IssueNoLogin && i.Reason != IssueLoginUnchecked)) {
			return false
		}
		if i.Using != "" && (!IsRunnable(i.Executor, i.Using) || i.installState() == "") {
			return false
		}
		if i.Failure != "" && (!ValidCause(i.Failure) || i.installState() != IssueInstallFailed) {
			return false
		}
		seen[i.Executor] = true
	}
	return true
}

func validIssue(reason string) bool {
	switch reason {
	case IssueCLIMissing, IssueVersionUnsupported, IssueNoLogin, IssueProbeFailed, IssueLoginUnchecked, IssueInstalling, IssueInstallFailed:
		return true
	}
	return false
}

// Steps of an own computer in the one readiness model (IMPL-077 G11, D-153, D-165), in the order the owner passes them.
const (
	// StepRevoked means the machine key was revoked; the computer never comes back.
	StepRevoked = "revoked"
	// StepDisconnected means the owner switched the computer off.
	StepDisconnected = "disconnected"
	// StepOffline means the program is not on the line: never started, stopped, or silent longer than OnlineWindow.
	StepOffline = "offline"
	// StepConsent means a provider is announced but the owner has not confirmed «use my sign-in» (D-165 item 1).
	StepConsent = "consent"
	// StepProviders means the program is on the line and no provider is ready; each provider says why.
	StepProviders = "providers"
	// StepReady means at least one provider is ready to run turns.
	StepReady = "ready"
)

// States of one provider of an own computer.
const (
	// ProviderReady means announced and confirmed.
	ProviderReady = "ready"
	// ProviderConsent means announced, waiting for the owner's «use my sign-in».
	ProviderConsent = "consent"
	// ProviderPending means not announced and the host gave no reason (a host that predates the reasons, or a probe in flight).
	ProviderPending = "pending"
	// ProviderUnknown means the computer is not on the line, so nothing current is known.
	ProviderUnknown = "unknown"
	// ProviderNeedsLogin means the provider refused every sign-in the computer would try; the owner signs in again.
	ProviderNeedsLogin = "needs_login"
	// ProviderNeedsBilling means the provider refuses requests until the owner settles the payment.
	ProviderNeedsBilling = "needs_billing"
	// ProviderNeedsConfirm means the program of the sign-in changed and waits for the owner's confirmation on the computer.
	ProviderNeedsConfirm = "needs_confirm"
	// ProviderDisabled means the owner switched off every sign-in of the provider.
	ProviderDisabled = "disabled"
	// ProviderLimited means every sign-in is out of its limit; ProviderReadiness.Until is the earliest reset.
	ProviderLimited = "limited"
	// ProviderNotAnswering means the provider keeps failing; the program tries again at ProviderReadiness.Until.
	ProviderNotAnswering = "not_answering"
)

// Runs reports whether a provider in this state may be tried for turns: ready, or announced and confirmed with the sign-in
// not checked (Evaluate gives IssueLoginUnchecked only then). Only ProviderReady is a confirmed readiness; Confirmed tells
// the two apart for what the owner is shown.
func Runs(state string) bool { return state == ProviderReady || state == IssueLoginUnchecked }

// Confirmed reports whether a provider in this state is known to run turns: announced, confirmed and signed in.
func Confirmed(state string) bool { return state == ProviderReady }

// OnlineWindow is how long after its last contact a computer still counts as on the line.
const OnlineWindow = 90 * time.Second

// ComputerFacts is what the readiness of one own computer is computed from: the Orchestrator's safe projection and the
// owner's consent kept by Core.
type ComputerFacts struct {
	// State is the owner's control state: active, disconnected or revoked.
	State string
	// HostState is the host admission state ("active" once registered); LastSeenAt its last contact, nil before any.
	HostState  string
	LastSeenAt *time.Time
	// Executors is the approved set, in its order; Announced the executors the host registered.
	Executors []string
	Announced []string
	// Issues are the reasons the host gave for executors it did not announce.
	Issues []ProviderIssue
	// Logins are the program's reported sign-ins, grouped by executor.
	Logins wire.ProviderLogins
	// Consented is the owner's «use my sign-in» for this computer (D-165).
	Consented bool
	// Now is the time of the reading.
	Now time.Time
}

// ProviderReadiness is the state of one provider of the set.
type ProviderReadiness struct {
	Executor string
	// State is ProviderReady, ProviderConsent, ProviderPending, ProviderUnknown or an issue word.
	State string
	// Progress is the percent downloaded while State is IssueInstalling, or while the own copy installs behind Using; 0 when unknown.
	Progress int
	// Using is the version of the owner's own CLI that runs the turns of this ready provider until the program's own copy is
	// installed (D-181); "" otherwise. The provider is announced and counts as any other: only the words about its CLI differ.
	Using string
	// OwnCopyFailed tells, with Using, that the last install of the own copy failed and will be tried again; false while it runs.
	OwnCopyFailed bool
	// OwnCopyCause is why the install failed (a Cause word) and OwnCopyCommand the command that installs the CLI by hand; both are
	// set while the install of the own copy has failed, whether or not the owner's CLI runs the turns meanwhile.
	OwnCopyCause   string
	OwnCopyCommand string
	// Until is when a limited or not answering provider is expected to answer again; nil for every other state and when unknown.
	Until *time.Time
}

// ComputerReadiness is the step of the computer and the state of each provider of its set.
type ComputerReadiness struct {
	Step      string
	Providers []ProviderReadiness
}

// Online reports whether the computer's program is on the line now.
func (f ComputerFacts) Online() bool {
	return f.HostState == "active" && f.LastSeenAt != nil && f.Now.Sub(*f.LastSeenAt) <= OnlineWindow
}

// Evaluate computes readiness with revoked, disconnected and offline taking precedence. Online providers carry the
// program's reason or pending when unannounced, and the reported sign-in readiness once announced and consented.
// The computer is ready when any provider can run, including a provider with an unchecked sign-in.
func Evaluate(f ComputerFacts) ComputerReadiness {
	if len(f.Executors) == 0 {
		// A projection without a set (an Orchestrator before the sets) knows only what the host announced.
		f.Executors = slices.Clone(f.Announced)
	}
	out := ComputerReadiness{Providers: make([]ProviderReadiness, 0, len(f.Executors))}
	online := f.State == "active" && f.Online()
	issues := map[string]string{}
	progress := map[string]int{}
	using := map[string]string{}
	ownInstall := map[string]string{}
	failure := map[string]string{}
	if ValidIssues(f.Issues) {
		for _, i := range f.Issues {
			issues[i.Executor] = i.Reason
			progress[i.Executor] = i.Progress
			using[i.Executor] = i.Using
			ownInstall[i.Executor] = i.installState()
			failure[i.Executor] = i.Failure
		}
	}
	ready, installing, announced := false, false, false
	for _, executor := range f.Executors {
		state := ProviderUnknown
		var until *time.Time
		isAnnounced := slices.Contains(f.Announced, executor)
		if online && isAnnounced {
			announced = true
		}
		switch {
		case !online:
		case isAnnounced && f.Consented:
			state, until = loginReadiness(f.Logins, executor, issues[executor], f.Now)
			ready = ready || Runs(state)
		case isAnnounced && issues[executor] == IssueNoLogin:
			state = IssueNoLogin
		case isAnnounced:
			state = ProviderConsent
		case issues[executor] == IssueLoginUnchecked:
			// Not announced: nothing runs whatever the sign-in, so an unchecked sign-in is not a way to run (review r2-computer R05).
			state = ProviderPending
		case issues[executor] != "":
			state = issues[executor]
		default:
			state = ProviderPending
		}
		item := ProviderReadiness{Executor: executor, State: state, Until: until}
		if state == IssueInstalling {
			item.Progress = progress[executor]
		}
		if online && isAnnounced && using[executor] != "" {
			// Announced and running on the owner's own CLI while the program's copy is being installed (D-181).
			item.Using, item.OwnCopyFailed, item.Progress = using[executor], ownInstall[executor] == IssueInstallFailed, progress[executor]
		}
		if online && ownInstall[executor] == IssueInstallFailed && (item.Using != "" || state == IssueInstallFailed) {
			item.OwnCopyCause, item.OwnCopyCommand = failure[executor], ManualInstallCommand(executor)
			if item.OwnCopyCause == "" {
				item.OwnCopyCause = CauseOther
			}
		}
		if state == IssueInstalling || state == IssueInstallFailed {
			installing = true
		}
		out.Providers = append(out.Providers, item)
	}
	switch {
	case f.State == "revoked":
		out.Step = StepRevoked
	case f.State == "disconnected":
		out.Step = StepDisconnected
	case !online:
		out.Step = StepOffline
	case len(f.Executors) == 0:
		// A computer connected with its program alone (D-173): nothing to confirm and nothing ready; the empty provider list
		// tells it from a computer whose providers are all unready.
		out.Step = StepProviders
	case !f.Consented && (announced || !installing):
		// While every provider is still being installed nothing is announced and the sign-in question would be early: the
		// step stays «providers», where each provider says what it waits for (D-173 item 7).
		// The wizard asks «use my sign-in» once the program is on the line, before the providers (D-165).
		out.Step = StepConsent
	case ready:
		out.Step = StepReady
	default:
		out.Step = StepProviders
	}
	return out
}
