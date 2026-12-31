package hostworker

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/clisupport"
	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/providerlogins"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/hostworker/clipolicy"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/contextstate"
	orch "github.com/shanja-glinka/agent-threads/services/main/internal/domain/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/producttools"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/loopv1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/orchv1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	ws1 "github.com/shanja-glinka/agent-threads/services/main/internal/wire/worksessionv1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workskillv1"
)

// TurnStage is one stage of a turn this host runs, reported to Config.Stage and to AssistantLoops.WithStage: the surface and
// route of the turn, the stage code, the Orchestrator job of a Work turn and the Messenger command of a loop input when the host
// knows them, and the time since the host took the turn or the input.
type TurnStage struct {
	Surface string
	Route   string
	Stage   string
	JobID   string
	TaskID  string
	// Traceparent carries the originating request trace of a loop input.
	Traceparent string
	Since       time.Duration
	// Attrs are the stage's own bounded attributes, ids and codes, written after the fields above.
	Attrs []slog.Attr
}

// Config describes one host.
type Config struct {
	Speech *Speech
	// F5 is the candidate link of Discussion attempts (IMPL-083 phase 5 H); nil keeps the host off the shared loop.
	DiscussionLink ports.LoopHostLink
	// Personal limits computer-help declaration to the enrolled owner computer.
	Personal bool
	// SupportsVariables reports whether the device link installed a registry handler.
	SupportsVariables bool
	// ComputerUseCommand is the host's lease-aware Codex Computer Use bridge, or empty when the native client is unavailable.
	ComputerUseCommand string
	// TaskJournals finds the native session a turn of a task session goes on in (IMPL-072 A1); nil keeps every Work turn a start of the whole input
	// and the host does not announce work_task_session_v1.
	TaskJournals ports.SessionJournals
	// WithholdHandoff keeps the host from announcing work_handoff_v1 and work_task_session_v1 (EXPERIMENTAL, the variant B0 of the comparison P9 of
	// IMPL-072, HOST_WORK_EXPERIMENT_BASELINE=no-handoff): Core then freezes the cooperator prompt version of a computer without them for a new work.
	// False, the default, changes nothing.
	WithholdHandoff bool
	// TaskSessionRetention is how long an unused root of a task session stays before the sweep at start removes it; zero is defaultTaskRetention.
	TaskSessionRetention time.Duration
	// ToolServers creates the private per-attempt MCP transport; nil refuses this profile.
	ToolServers ports.ToolServerFactory
	// ReadPage reads public pages under the network policy installed by the host.
	ReadPage func(context.Context, string) (string, string, string, error)
	// WorkParticipantTools starts fixed attempt-scoped participant skills over private loopback MCP.
	WorkParticipantTools ports.WorkParticipantToolServerFactory
	// WorkParticipantCaller invokes the local Work core with the host-held attempt binding.
	WorkParticipantCaller ports.WorkParticipantCaller
	// PersonalRoleTools serves only the role tools frozen for a same-owner Messenger task.
	PersonalRoleTools ports.PersonalRoleToolServerFactory
	// PersonalRoleRunner executes one frozen role command through the existing no-shell role executor.
	PersonalRoleRunner ports.PersonalRoleCommandRunner
	// FileChanges syncs the private file-change journal with the server on this computer's connection.
	FileChanges *FileChanges
	// NativeTools selects the protected launcher path; the launcher and CLI
	// still enforce it, and an unprovisioned root helper refuses before spawn.
	NativeTools     bool
	NativeToolGuard ports.NativeToolGuard
	// LocalAuthority completes a local start with the provider authority and route Core signed for its lease. Nil leaves every
	// local start without authority, and the pipeline refuses it before any spawn (IMPL-083 phase 4 block R).
	LocalAuthority LocalAuthoritySource
	// AssistantTools starts the attempt-scoped loopback server that offers a local assistant turn its representative actions. Nil refuses
	// every local turn before its CLI runs (IMPL-083 phase 4 L6).
	AssistantTools ports.AssistantToolServerFactory
	// LocalAssistant relays the actions of a local turn to the work core and records the final each applied say commits. Nil refuses every
	// local turn before its CLI runs.
	LocalAssistant *LocalAssistantActs
	// Telegram answers the Telegram tools a personal Work attempt is offered: its reads, and its writes once the host gate is set. Nil
	// offers no Telegram tools (IMPL-084 phase 3-T3).
	Telegram *TelegramTools
	// TelegramServers starts the attempt-scoped loopback server that offers those tools. Nil offers none.
	TelegramServers ports.TelegramToolServerFactory
	// WorkTelegram is the link to the Telegram write gate of the local work core. A personal Work attempt is offered the write tools only through
	// it: every write asks the work core for its grant first. Nil leaves a Work attempt with the read tools alone (IMPL-084 phase 3-T4b).
	WorkTelegram ports.WorkTelegramCaller

	HostID     string
	Version    string
	Principals []ports.PrincipalInfo
	// Stage observes Work stages on a separate goroutine. A stalled observer never holds a turn.
	Stage func(context.Context, TurnStage)
	// StageDropped counts a discarded Work stage without waiting for log output.
	StageDropped func()
	// Executors maps executor name (codex, claude) to its CLI adapter.
	Executors map[string]ports.CLIExecutor
	// Logins are the provider logins of this computer (IMPL-084 D-192). When set, a turn runs on the login the registry chooses for it,
	// and LoginExecutor gives the CLI executor of each login; nil runs every turn on Executors, as before.
	Logins LoginRoutes
	// LoginExecutor returns the CLI executor of a login; ok is false when the host has none for it, which makes the login unable to run
	// turns. Nil gives the default login of each executor the program's executor of that name.
	LoginExecutor func(providerlogins.Login) (ports.CLIExecutor, bool)
	// StateRoot holds per-binding workdirs and homes; never a shared HOME.
	StateRoot string
	// Journal durably fences provider executions and spools receipt delivery.
	Journal ports.ReceiptJournal
	// StopProof proves the end of one launcher turn (the launcher's Prove: it stops the unit and
	// takes the completion proof; nil means proven). The sweeps remove a root or copy that carries
	// an unproven-stop marker, and the attempt CLI folders left in a root, only after it. Nil
	// proves nothing, so such roots stay.
	StopProof func(turn string) error
	// NativeStateStore optionally captures, verifies and restores a separately
	// verified native-files capability. Nil disables capture and blocks every
	// resume envelope; a store restores only an Orchestrator-accepted reference
	// for an admitted delta turn.
	NativeStateStore ports.NativeStateStore
	// Instrumental consumes separately authorized task envelopes. Nil refuses
	// them before files, credentials or ordinary provider CLI preparation.
	Instrumental ports.InstrumentalTaskExecutor
	// Transfers reports whether this host takes worker transfers (IMPL-059 B5b-2). Nil or a false answer keeps
	// worker_transfer_v1 out of the announced capabilities, so the Orchestrator never moves data to or from it.
	Transfers TransferReadiness
	// CrossPerson names the executors whose adapter applies the personal deny profile of a run that
	// needs it (D-92 item 8). Only a true entry may announce orch.CrossPersonFeature, and only for an
	// allow-listed binary; any other executor refuses such runs with resource_unavailable.
	CrossPerson map[string]bool
	// Env is the base environment every CLI receives (PATH, locale).
	Env         []string
	Concurrency int
	Backoff     time.Duration
	// StartupReplayBudget bounds how long polling waits for the first
	// receipt replay pass; zero means [defaultStartupReplayBudget].
	StartupReplayBudget time.Duration
	// RegisterFailed is called with the error of each failed registration, whichever path sent it; nil does nothing. A personal
	// computer uses it to read its approved providers at once, since the Orchestrator refuses a registration outside them (D-173).
	RegisterFailed func(err error)
	// Fetcher reads attachment content from Core; nil leaves every
	// promised attachment unreadable with a note.
	Fetcher ports.AttachmentFetcher
	// Credentials reports the stable semantic version of each principal
	// (SM-A12); nil announces every principal with an empty version.
	Credentials ports.CredentialStore
	// ProviderKeys reveals a user's own provider key to one dispatched
	// attempt (IMPL-050 D-B); nil refuses own-key envelopes with no_send.
	ProviderKeys ports.ProviderKeySource
	// Commands executes control commands of the Orchestrator inbox
	// (SM-A11); nil disables command polling.
	Commands ports.CommandHandler
	// CommandPoll is how often the host asks for queued commands.
	CommandPoll time.Duration
	// AssistantLoop announces the assistant session (IMPL-083) for a Codex whose app-server version the registry checked; the
	// host must also route the loop commands to its runtime.
	AssistantLoop bool
	// AssistantWriteFence reports whether an executor serves a protected live session with a verified pipe deadline.
	AssistantWriteFence func(executor string) bool
	// AssistantVariablesReady reports whether the personal registry has a device gate and an isolated runner.
	AssistantVariablesReady func() bool
	// NoteHelperPrivateRead invalidates Wordstat access for the originating request.
	NoteHelperPrivateRead func(*orchv1.LoopParent)
	// NoteWorkRead records a private Work attachment before it reaches a provider.
	NoteWorkRead func(context.Context, string) error
	// AssistantHandsProbe starts a behavioral probe and AssistantHandsReady checks its result for one binary.
	AssistantHandsProbe func(string, ports.Capabilities)
	AssistantHandsReady func(executor, digest string) bool
	// StartupProbesPending reports whether background checks can still change the first inventory.
	StartupProbesPending func() bool
	// AssistantExecutor reports whether the assistant session of an executor runs on this host; nil announces every executor its CLI
	// version allows. A system host sets it so it announces only the executors it isolates (IMPL-083 F01).
	AssistantExecutor func(executor string) bool
	// CommandWake, when set, triggers an immediate command poll (the
	// Orchestrator's hint over the terminal link of work sessions).
	CommandWake <-chan struct{}
	// UpdateWake asks the personal updater to check the signed feed when the server refuses this release.
	UpdateWake chan<- struct{}
	// KeepAwake holds the computer from sleep until release is called; nil on a host that is nobody's own computer (D-238).
	KeepAwake func() (release func())
	// Now is the clock of registration generations; nil uses time.Now.
	Now func() time.Time
	// Gate is the admission barrier that a personal update drains before it switches (IMPL-059 B15c): every poll for
	// a turn and every claim of commands is admitted through it. Nil admits everything.
	Gate *Gate
	// Program reports the update status of the personal program, sent with the registration; nil reports none.
	Program func() *ports.ProgramStatus
	// Issues records why the probe leaves an executor out (IMPL-077 G11); the same record wraps Program, so the reasons go
	// with the registration and every poll. Nil records nothing.
	Issues *ProviderIssues
	// WorkCoreDir is the data directory of the local Work core on this machine (IMPL-067 B3). Every provider turn
	// denies it through ToolDenyPaths, so a model tool cannot read the work database or its socket. Empty adds nothing.
	WorkCoreDir string
	// WorkCoop is the readiness of this computer to run Work with the cooperation: it allows the host to announce
	// workbridgev1.CapabilityWorkCoop, the cooperation protocol of a work (IMPL-067 10F, K117): the action schemas of the
	// cooperator and the ambient, the messages between participants, the signals and the status. It is set by `breans
	// work on` (-workcoop, R-008) or by the configuration of the host (HOST_WORK_COOP_ENABLED), and the host announces the
	// protocol, while this worker supervises a work core, only while that core is verified and live (see withWorkCore): the
	// cooperation is run by that core. Core announces its own side separately and its emergency switch (WORK_COOP_ENABLED)
	// outranks it; the choice of one work is its own switch "Cooperation".
	WorkCoop bool
	// Work is the Work folder and MCP support of a personal machine (IMPL-067 B4); nil announces no workspace capability and
	// refuses every Work grant.
	Work *WorkHost
	// StandIns watches a work folder for what the sandbox of a CLI leaves in it. Nil where the sandboxes leave nothing (macOS).
	StandIns func(folder string) StandIns
	// WorkCore reports the state of the local work core of this computer (IMPL-067 B5c-2): the host announces
	// workbridgev1.CapabilityWorkCoreEnabled while the owner has Work turned on and workbridgev1.CapabilityWorkCore only while
	// the core is verified, runs and answers. It is read at every registration and every WorkCoreWatch. Nil announces
	// neither, as a host that predates the work core.
	WorkCore func() WorkCoreState
	// WorkCoreWatch is how often the host checks that the announcement still matches WorkCore; zero takes five seconds.
	WorkCoreWatch time.Duration
	// WorkFiles is the transfer of the files of a Work between the store of this computer and Core (IMPL-071 P7, stage 3). Its
	// presence announces workfilesv1.CapabilityWorkFilesV1 while the work core is live. No turn calls it yet (stages 4 and 5).
	WorkFiles *WorkFileTransfer
}

// VariableProtection scans outgoing data against values used on this computer.
type VariableProtection interface {
	Active() bool
	Contains([]byte) bool
	Unsafe(io.Reader) bool
}

// Worker runs envelopes for one host. It is safe to Run once.
type Worker struct {
	// Protected checks outgoing data against variables used on this computer.
	Protected VariableProtection
	// Only an early empty response can wake the fenced command inbox.
	// Ordinary long-poll expiry must not add traffic to an idle computer.
	pollTimeoutNS atomic.Int64
	commandHint   chan struct{}
	stageDispatch workStageDispatch
	link          ports.HostLink
	cfg           Config
	log           *slog.Logger
	// turnFilesSvc is the service of the files of the Work turns of this worker, made at its first use (see turnFiles).
	turnFilesSvc  *WorkTurnFiles
	turnFilesOnce sync.Once
	// localSkills are the skills of this computer that a helper of a computer task may run by (IMPL-085) and that the teams of the owner's
	// personal Works read (D-251); nil on a computer that indexes none.
	localSkillsMu sync.Mutex
	localSkills   *LocalSkills
	// workTelegram journals the Telegram writes of the Work attempts until the work core has their receipts; nil without a work core link or a
	// state root, and then a Work attempt gets no Telegram write tool.
	workTelegram *workTelegramJournal
	// caps are the capabilities each executor showed at its last probe; guarded by mu, because a registration (a credential
	// activation) probes while turns are handled.
	caps map[string]ports.Capabilities
	// workCaps are the Work capabilities each executor earned at its last probe, with the binary they were earned on; guarded by mu.
	workCaps map[string]workCapState
	// shellOK is whether the last probe of the terminal of a work passed (the computer's own marker, no CLI is behind it). It is atomic:
	// the announcement reads it while mu is held.
	shellOK atomic.Bool
	// updateNoted is set once the worker has told the owner that the Orchestrator refuses its release (host_update_required); it is cleared
	// by the next poll that is not refused, so the message appears once per episode, not once per poll.
	updateNoted atomic.Bool
	// announced are the executors of the last probe as they were announced, without the Work capabilities (those are added from
	// workCaps when an inventory is sent); guarded by mu. It lets a withdrawal be announced without probing again.
	announced map[string]ports.ExecutorInfo
	// confirmed is the inventory the Orchestrator last accepted, by executor, and confirmedOnce says one was accepted at all;
	// guarded by mu. The announcement owed to the Orchestrator is whatever differs between it and the inventory this worker would
	// announce now (see reannounce).
	confirmed     map[string]ports.ExecutorInfo
	confirmedOnce bool
	// unavailable tracks failed CLI probes of a system host and of a personal computer, excluding policy blocks and unresolved stops.
	// Guarded by mu.
	unavailable map[string]bool
	// workOwed are the probes of the Work capabilities that have to be made again, by executor (see [Worker.RetryProbes]). Guarded by mu.
	workOwed map[string][]string
	// newDebt wakes [Worker.RetryProbes] when a check has just broken off.
	newDebt chan struct{}
	// withdrawGen counts, per executor, the withdrawals of its Work admission (also those that found nothing to withdraw): a probe
	// that started before one of them must not publish its result, because the binary it probed may no longer be the one that runs;
	// guarded by mu.
	withdrawGen map[string]uint64
	// probePublishHook, when set, runs in a Work probe right before its result is published; tests pause the probe there.
	probePublishHook func(executor string)
	// regMu serialises the registrations of this worker: a probe-and-register and a re-announcement never interleave.
	regMu sync.Mutex
	// startupWaited keeps failed registrations from restarting the startup budget under regMu.
	startupWaited bool
	// announcedLogin is, per executor, the key of the provider login (loginAnnounceKey) the last probe announced the capabilities of; guarded by
	// mu. A computer without a login registry keeps none (IMPL-084 D-192 §4).
	announcedLogin map[string]string
	// refreshMu serialises the probes of a changed binary (refreshProbe).
	refreshMu sync.Mutex
	// standIns are the folders of the workspace turns that run now (see watchStandIns); standInMu guards them.
	standInMu sync.Mutex
	standIns  map[string]*standInWatch
	// jobs are the long jobs of this computer whose result is not out yet (D-238).
	jobs jobBook

	lease time.Duration

	mu         sync.Mutex
	generation int64
	accepted   map[string]ports.PrincipalInfo
	// unproven names the attempts (by file name) whose turn end was not proven in this process;
	// their roots and restored copies stay (keepAttempt).
	unproven map[string]struct{}
	// ready is closed once the journal is recovered and the main loop runs (IMPL-059 B15c; see Ready).
	ready     chan struct{}
	readyOnce sync.Once
}

// Ready returns a channel that is closed once Run has registered, recovered its journal and started its main loop. The
// caller confirms a personal release only after this (IMPL-059 B15c).
func (w *Worker) Ready() <-chan struct{} {
	return w.ready
}

// RegisteredVersions returns a snapshot of the CLI versions in the last inventory accepted by the Orchestrator.
func (w *Worker) RegisteredVersions() map[string]string {
	w.mu.Lock()
	defer w.mu.Unlock()
	versions := make(map[string]string, len(w.confirmed))
	for name, info := range w.confirmed {
		versions[name] = info.CLIVersion
	}
	return versions
}

// program returns the update status of the personal program, or nil when none is reported.
func (w *Worker) program() *ports.ProgramStatus {
	if w.cfg.Program == nil {
		return nil
	}
	return w.cfg.Program()
}

func audioInputSupported(name, version string) bool {
	return name == "codex" && (clisupport.Range{From: "0.180.0", To: version}).Contains(version)
}

// assistantLoopAnnounced reports whether the loop is announced for executor at its CLI version: the host runs the assistant sessions,
// and the executor is one of them when the host names them (IMPL-083 F01).
func (w *Worker) assistantLoopAnnounced(name, version string) bool {
	return w.cfg.AssistantLoop && (w.cfg.AssistantExecutor == nil || w.cfg.AssistantExecutor(name)) && clisupport.AppServer(name, version)
}

// New builds a worker.
func New(link ports.HostLink, cfg Config, log *slog.Logger) *Worker {
	if cfg.Concurrency <= 0 {
		cfg.Concurrency = 1
	}
	if cfg.Backoff <= 0 {
		cfg.Backoff = time.Second
	}
	if cfg.StartupReplayBudget <= 0 {
		cfg.StartupReplayBudget = defaultStartupReplayBudget
	}
	if cfg.CommandPoll <= 0 {
		cfg.CommandPoll = 3 * time.Second
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	w := &Worker{link: link, cfg: cfg, log: log, caps: map[string]ports.Capabilities{}, announced: map[string]ports.ExecutorInfo{}, accepted: map[string]ports.PrincipalInfo{}, ready: make(chan struct{}), newDebt: make(chan struct{}, 1)}
	if cfg.Commands != nil {
		w.commandHint = make(chan struct{}, 1)
	}
	if cfg.WorkTelegram != nil && cfg.StateRoot != "" {
		w.workTelegram = newWorkTelegramJournal(cfg.StateRoot, cfg.WorkTelegram, log)
	}
	// Every host says with every poll which registration generation it holds: the Orchestrator refuses a poll that names none, because it
	// comes from a process that holds no registration, and never hands work, a Discussion turn included, to an older process of the same
	// host (IMPL-083 phase 5 FIN-ORCH-05, IMPL-084 phase 7 A06). A link that cannot carry it polls as before.
	if b, ok := link.(interface{ BindGeneration(func() int64) }); ok {
		b.BindGeneration(w.Generation)
	}
	return w
}

// Probe asks every CLI for its capabilities without calling a model. A
// blocked executor is not announced, so the host never receives its work.
func (w *Worker) Probe(ctx context.Context) []ports.ExecutorInfo {
	return w.probeSome(ctx, "")
}

// probeSome is Probe of one executor (only) or of all of them (only empty). The one-executor probe leaves the caches of the others
// as they are and does not probe the terminal again.
func (w *Worker) probeSome(ctx context.Context, only string) []ports.ExecutorInfo {
	return w.probeExecutors(ctx, only, only == "")
}

// probeExecutors is probeSome with the choice of whether the Work capabilities are probed too: a full probe does, and so does the probe
// that follows a change of the announced provider login, which earns them on the binary of the new login.
func (w *Worker) probeExecutors(ctx context.Context, only string, withWork bool) []ports.ExecutorInfo {
	var out []ports.ExecutorInfo
	seen := map[string]bool{}
	// The transfer contract is a property of the host's launcher, so one probe serves every executor.
	transfers := w.cfg.Transfers != nil && w.cfg.Transfers.Ready(ctx)
	// The terminal of a work is the computer's own capability: probed once per probe, whatever executors there are.
	if only == "" {
		w.probeShell(ctx)
	}
	for name, exec := range w.cfg.Executors {
		if only != "" && name != only {
			continue
		}
		if w.cfg.Logins != nil && !wire.APIExecutor(name) {
			// The capabilities announced are those of the first login that can be announced, and an executor none of whose logins can is
			// withdrawn with the reason no_login (IMPL-084 D-192 §4, r5 item M1-M2).
			login, announceable := w.cfg.Logins.Announced(name)
			w.setAnnouncedLogin(name, loginAnnounceKey(login, announceable))
			if !announceable {
				// Every login waits for the owner. The executor stays announced on its primary login, so the person's turns still reach
				// this computer and end with the cause and the action (provider_logins_exhausted:<cause>) instead of an executor that is
				// gone (IMPL-087 F05); without a primary login the executor is withdrawn with the reason no_login.
				primary, found := w.cfg.Logins.Default(name)
				if !found {
					w.cfg.Issues.record(name, clisupport.IssueNoLogin)
					w.log.WarnContext(ctx, "executor has no login to announce", slog.String("executor", name))
					continue
				}
				login = primary
			}
			loginExec, found := w.loginExecutor(login, name)
			if !found {
				w.cfg.Issues.record(name, clisupport.IssueProbeFailed)
				w.log.WarnContext(ctx, "login of the executor has no CLI", slog.String("executor", name))
				continue
			}
			exec = loginExec
		}
		// Taken before the executor is asked: a withdrawal after this point discards the Work result of this probe.
		start := w.probeBaseOf(name)
		caps, err := exec.Probe(ctx)
		issue := probeIssue(err, caps)
		w.cfg.Issues.record(name, issue)
		if w.cfg.NativeTools || w.cfg.Personal {
			w.mu.Lock()
			if err != nil && issue == clisupport.IssueProbeFailed && caps.Blocked == "" && !errors.Is(err, ports.ErrCredentialRecovery) {
				if w.unavailable == nil {
					w.unavailable = make(map[string]bool)
				}
				if !w.unavailable[name] {
					w.brokeOff()
				}
				w.unavailable[name] = true
			} else {
				delete(w.unavailable, name)
			}
			w.mu.Unlock()
		}
		if err != nil || caps.Blocked != "" {
			w.log.WarnContext(ctx, "executor blocked", slog.String("executor", name), slog.Any("error", err), slog.String("reason", caps.Blocked))
			continue
		}
		seen[name] = true
		caps.Features = slices.Clone(caps.Features)
		if w.cfg.PersonalRoleTools != nil && w.cfg.PersonalRoleRunner != nil && slices.Contains(caps.Features, workParticipantMCPFeature) {
			if _, ok := w.link.(ports.PersonalRoleToolLink); ok {
				caps.Features = append(caps.Features, orch.CapabilityPersonalRoleToolsV1)
				if w.cfg.FileChanges != nil {
					caps.Features = append(caps.Features, orch.CapabilityFileChanges)
				}
				if _, supportsImageOutput := w.cfg.PersonalRoleRunner.(ports.PersonalRoleImageOutputCommandRunner); supportsImageOutput {
					caps.Features = append(caps.Features, orch.CapabilityPersonalRoleImageOutputV1)
				}
			}
		}
		w.mu.Lock()
		w.caps[name] = caps
		w.mu.Unlock()
		if w.cfg.Instrumental != nil && w.cfg.Instrumental.RuntimeSupported(ctx, name) {
			caps.Features = append(caps.Features, "instrumental_task_v1")
		}
		if transfers && !wire.APIExecutor(name) {
			caps.Features = append(caps.Features, orch.TransferFeature)
		}
		if clisupport.ResumeAcrossModels(name, caps.CLIVersion) {
			caps.Features = append(caps.Features, workbridgev1.CapabilityResumeAcrossModelsV1)
		}
		if w.crossPersonReady(name, caps.CLIVersion) {
			caps.Features = append(caps.Features, orch.CrossPersonFeature)
		}
		if w.assistantLoopAnnounced(name, caps.CLIVersion) {
			caps.Features = append(caps.Features, loopv1.Capability)
			if w.cfg.AssistantWriteFence != nil && w.cfg.AssistantWriteFence(name) {
				// The protected transport here keeps the strict input order of IMPL-083 phase 5 P (a durable inbox receipt): every protected input
				// carries that order from its handout (IMPL-084 phase 4-ORD), so the write fence announces it too.
				caps.Features = append(caps.Features, loopv1.CapabilityWriteFence, loopv1.CapabilityTools, loopv1.CapabilityAssignment,
					loopv1.CapabilityInitiativeReturn, loopv1.CapabilityBreans, loopv1.CapabilityGroupThoughts, loopv1.CapabilityTranscribe)
				if audioInputSupported(name, caps.CLIVersion) {
					caps.Features = append(caps.Features, loopv1.CapabilityAudioInput)
				}
				if w.keepsJobs(exec) {
					caps.Features = append(caps.Features, loopv1.CapabilityComputerJob)
				}
				if w.cfg.Personal && w.cfg.AssistantHandsProbe != nil {
					w.cfg.AssistantHandsProbe(name, caps)
				}
			}
		}
		// The check of the look of a message (D-183 item 5) is served only when the tool server factory can start its listener; the Orchestrator
		// hands the policy to a host that says so and the policy "none" to an older one (IMPL-078 debt).
		if _, ok := w.cfg.ToolServers.(ports.FactsServerFactory); ok && w.cfg.ReadPage != nil {
			caps.Features = append(caps.Features, producttools.FactsFeature)
		}
		if _, ok := w.cfg.ToolServers.(ports.RichCheckServerFactory); ok {
			caps.Features = append(caps.Features, producttools.RichCheckFeature)
		}
		caps.Features = append(caps.Features, producttools.ObserveOnlyFeature)
		// A host with a ready candidate link announces the Discussion protocol of IMPL-083 phase 5; the Orchestrator hands a Discussion turn only
		// to a host that did, since an older one would run the turn without being able to submit its candidate (FIN-ORCH-02).
		if linkReady(w.cfg.DiscussionLink) {
			caps.Features = append(caps.Features, ports.DiscussionCapability)
		}
		// This program and the local work core (cmd/workcore) are installed together, and the core records the human
		// author of a delegated message (D-114), so the host announces it unconditionally.
		caps.Features = append(caps.Features, workbridgev1.CapabilityWorkAuthorV1)
		// The teams of the owner's personal Works may read the skills of this computer (D-251).
		if w.servesOwnerSkills(caps.Features) {
			caps.Features = append(caps.Features, workbridgev1.CapabilityWorkOwnerSkillsV1)
		}
		// This program reads the context of a session start apart from its task (review R4-01): the Orchestrator sends it only to
		// a host that says so.
		caps.Features = append(caps.Features, ws1.CapabilityStartContextV1)
		// The work core markers follow the state of the supervised core at this moment (IMPL-067 B5c-2); a later change is paid
		// by the re-announcement (announcedInventory builds them again).
		caps.Features = w.withWorkCore(caps.Features)
		// The folder and MCP capabilities are announced only after their probes passed on this very binary (item 12).
		base, _ := json.Marshal(caps.Features)
		w.mu.Lock()
		if w.announced == nil {
			w.announced = map[string]ports.ExecutorInfo{}
		}
		w.announced[name] = ports.ExecutorInfo{Executor: name, CLIVersion: caps.CLIVersion, BinaryDigest: caps.BinaryDigest, Capabilities: base, VerifiedVersion: caps.VerifiedVersion}
		w.mu.Unlock()
		if withWork {
			// A single refresh after a changed binary leaves the Work capabilities to the next full probe (item 12).
			caps.Features = append(caps.Features, w.workProbeAt(ctx, name, exec, caps, start, workProbes())...)
		}
		caps.Features = w.withAssistantHands(caps.Features, name, caps.BinaryDigest)
		raw, _ := json.Marshal(caps.Features)
		out = append(out, ports.ExecutorInfo{Executor: name, CLIVersion: caps.CLIVersion, BinaryDigest: caps.BinaryDigest, Capabilities: raw, VerifiedVersion: caps.VerifiedVersion})
	}
	// The caches are the result of this probe: an executor it left out (blocked, or failed to answer) is neither admitted nor
	// announced by anything built from them later, a re-announcement included.
	w.mu.Lock()
	probed := func(name string) bool { return only == "" || name == only }
	for name := range w.caps {
		if !seen[name] && probed(name) {
			delete(w.caps, name)
		}
	}
	for name := range w.announced {
		if !seen[name] && probed(name) {
			delete(w.announced, name)
		}
	}
	for name := range w.workCaps {
		if !seen[name] && probed(name) {
			delete(w.workCaps, name)
		}
	}
	w.mu.Unlock()
	sort.Slice(out, func(i, j int) bool { return out[i].Executor < out[j].Executor })
	return out
}

// keepsJobs reports whether a helper on this CLI gets a working folder here, so a long job can go on in it, and the journal can prove the
// end of a leg the program lost (D-238).
func (w *Worker) keepsJobs(exec ports.CLIExecutor) bool {
	_, folder := exec.(WorkspaceExecutor)
	_, proofs := w.cfg.Journal.(ports.TurnProofJournal)
	return w.cfg.Personal && w.cfg.Work != nil && w.cfg.StateRoot != "" && folder && proofs
}

// setAnnouncedLogin records which login the probe of the executor announced.
func (w *Worker) setAnnouncedLogin(executor, key string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.announcedLogin == nil {
		w.announcedLogin = map[string]string{}
	}
	w.announcedLogin[executor] = key
}

// loginAnnounceKey names the login an announcement was built from, with its generation; "-" is no login. A change of the key is a change
// of what the Orchestrator must be told.
func loginAnnounceKey(l providerlogins.Login, announceable bool) string {
	if !announceable {
		return "-"
	}
	return l.ID + "#" + strconv.FormatInt(l.Generation, 10)
}

// announcedLoginID returns the ID of the login the last probe of the executor announced, "" when it announced none or the computer has no
// login registry.
func (w *Worker) announcedLoginID(executor string) string {
	w.mu.Lock()
	defer w.mu.Unlock()
	id, _, _ := strings.Cut(w.announcedLogin[executor], "#")
	if id == "-" {
		return ""
	}
	return id
}

// refreshLoginAnnouncements probes again each executor whose announced login is not the one the registry would announce now: the first
// login that is enabled and not blocked changed, because a turn found a login limited out or signed out, the owner reordered or switched
// off logins, or a login was added or removed (IMPL-084 D-192 §4). The probe replaces what the host holds of the executor, and the
// caller then pays the difference to the Orchestrator (reannounce). Nothing is probed before the first registration was accepted, and
// nothing when no announced login changed.
func (w *Worker) refreshLoginAnnouncements(ctx context.Context) {
	if w.cfg.Logins == nil {
		return
	}
	w.mu.Lock()
	registered := w.confirmedOnce
	w.mu.Unlock()
	if !registered {
		return
	}
	for name := range w.cfg.Executors {
		if wire.APIExecutor(name) {
			continue
		}
		login, announceable := w.cfg.Logins.Announced(name)
		want := loginAnnounceKey(login, announceable)
		if !w.announcedLoginIs(name, want) {
			w.refreshMu.Lock()
			if !w.announcedLoginIs(name, want) {
				probeCtx, cancel := context.WithTimeout(ctx, refreshProbeTimeout)
				w.probeExecutors(probeCtx, name, true)
				cancel()
			}
			w.refreshMu.Unlock()
		}
	}
}

// announcedLoginIs reports whether the last probe of the executor announced the login with key.
func (w *Worker) announcedLoginIs(executor, key string) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	held, probed := w.announcedLogin[executor]
	return probed && held == key
}

// refreshProbe probes the executor again and replaces what the host holds of it (the capabilities, the announcement, the Work
// admission) when its binary is not the one held any more. Turns that find the binary changed at the same moment wait for each other:
// the first probes, the next see the probe already replaced and do not repeat it.
func (w *Worker) refreshProbe(ctx context.Context, executor string, current ports.Capabilities) {
	w.refreshMu.Lock()
	defer w.refreshMu.Unlock()
	if held, ok := w.capsOf(executor); ok && sameBinary(held, current) {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, refreshProbeTimeout)
	defer cancel()
	w.probeSome(ctx, executor)
}

// RetryUnavailable probes only failed system CLIs after a partial registration. Healthy providers keep polling.
// Re-announcement uses the ordinary inventory comparison so a failed probe never rotates the host generation.
func (w *Worker) RetryUnavailable(ctx context.Context, interval time.Duration) {
	if !w.cfg.NativeTools || w.cfg.Personal || w.cfg.Logins != nil || interval <= 0 {
		return
	}
	select {
	case <-ctx.Done():
		return
	case <-w.Ready():
	}
	for sleep(ctx, interval) {
		if w.retryFailedProbes(ctx) {
			w.reannounce(ctx)
		}
	}
}

func (w *Worker) retryFailedProbes(ctx context.Context) bool {
	if !w.regMu.TryLock() {
		return false
	}
	defer w.regMu.Unlock()
	if !w.refreshMu.TryLock() {
		return false
	}
	defer w.refreshMu.Unlock()
	w.mu.Lock()
	names := make([]string, 0, len(w.unavailable))
	for name := range w.unavailable {
		names = append(names, name)
	}
	w.mu.Unlock()
	for _, name := range names {
		if ctx.Err() != nil {
			return false
		}
		probeCtx, cancel := context.WithTimeout(ctx, refreshProbeTimeout)
		w.probeExecutors(probeCtx, name, true)
		cancel()
	}
	return len(names) != 0
}

// refreshProbeTimeout bounds the probe that follows a changed binary or a system CLI outage.
const refreshProbeTimeout = time.Minute

// crossPersonReady reports whether this host runs the personal deny profile for executor at the CLI
// version it actually runs: the adapter applies it (Config.CrossPerson) and the version is allow-listed.
func (w *Worker) crossPersonReady(executor, version string) bool {
	return w.cfg.CrossPerson[executor] && orch.CrossPersonSafeVersion(executor, version)
}

// announce lists the principals whose CLIs probed unblocked, each with the
// current version of its credential (SM-A10 step 1).
func (w *Worker) announce(ctx context.Context) []ports.PrincipalInfo {
	var principals []ports.PrincipalInfo
	for _, p := range w.cfg.Principals {
		if !slices.ContainsFunc(p.Executors, func(e string) bool { _, ok := w.capsOf(e); return ok }) {
			continue
		}
		if w.cfg.Credentials != nil && !wire.APIExecutor(p.Provider) {
			version, err := w.cfg.Credentials.Version(ctx, p.ID)
			if err != nil {
				w.log.WarnContext(ctx, "credential version unavailable", slog.String("principal", p.ID), slog.Any("error", err))
			}
			p.CredentialVersion = version
		}
		principals = append(principals, p)
	}
	return principals
}

// Digest fingerprints an inventory so a repeated registration of the same
// generation is recognised and a changed one conflicts (SM-A10 step 4).
func Digest(executors []ports.ExecutorInfo, principals []ports.PrincipalInfo) string {
	h := sha256.New()
	enc := json.NewEncoder(h)
	_ = enc.Encode(executors)
	_ = enc.Encode(principals)
	return hex.EncodeToString(h.Sum(nil))[:32]
}

// Register announces the inventory under a new generation and keeps only
// the bindings the Orchestrator accepted (SM-A10 step 3). It is called at
// start and again after a credential activation.
func (w *Worker) Register(ctx context.Context) error {
	if w.cfg.Journal == nil {
		return ErrJournalRequired
	}
	w.regMu.Lock()
	executors := w.Probe(ctx)
	if w.cfg.Personal && !w.startupWaited && w.cfg.StartupProbesPending != nil {
		w.startupWaited = true
		wait, cancel := context.WithTimeout(ctx, 20*time.Second)
		for w.cfg.StartupProbesPending() {
			if !sleep(wait, 50*time.Millisecond) {
				break
			}
		}
		cancel()
		if ctx.Err() != nil {
			w.regMu.Unlock()
			return ctx.Err()
		}
		executors = w.announcedInventory()
	}
	err := w.sendRegistration(ctx, executors)
	w.regMu.Unlock()
	if err == nil {
		// A withdrawal that came in while the probe ran differs from what was just accepted and goes out at once.
		w.reannounce(ctx)
	}
	return err
}

// sendRegistration sends the inventory under a new generation and keeps the bindings the Orchestrator accepted; once it has
// accepted, the executors sent are the confirmed inventory. The caller holds regMu.
func (w *Worker) sendRegistration(ctx context.Context, executors []ports.ExecutorInfo) error {
	principals := w.announce(ctx)
	// Strictly above the previous one: the same generation with another inventory is a conflict at the Orchestrator.
	generation := max(w.cfg.Now().UnixNano(), w.Generation()+1)
	result, lease, pollTimeout, err := w.link.Register(ctx, ports.HostRegistration{
		HostID: w.cfg.HostID, Version: w.cfg.Version, Generation: generation, Digest: Digest(executors, principals),
		SupportsVariables: w.cfg.Personal && w.cfg.SupportsVariables, WorkShell: w.shellEarned(), Executors: executors, Principals: principals, Program: w.program(),
	})
	if err != nil {
		// Every registration the Orchestrator does not accept ends here: the start-up one, a re-registration and a
		// re-announcement of a running worker alike (D-173: a provider taken off the computer shows itself so).
		if w.cfg.RegisterFailed != nil {
			w.cfg.RegisterFailed(err)
		}
		return err
	}
	accepted := map[string]ports.PrincipalInfo{}
	for _, b := range result.Bindings {
		switch b.Status {
		case ports.BindingAccepted:
			for _, p := range principals {
				if p.ID == b.ID {
					accepted[p.ID] = p
				}
			}
		case ports.BindingRejected:
			w.log.WarnContext(ctx, "binding rejected", slog.String("principal", b.ID), slog.String("reason", b.Reason))
		case ports.BindingWithdrawn:
			w.log.InfoContext(ctx, "binding withdrawn", slog.String("principal", b.ID))
		}
	}
	w.mu.Lock()
	w.pollTimeoutNS.Store(int64(pollTimeout))
	w.lease, w.generation, w.accepted = lease, generation, accepted
	w.confirmed, w.confirmedOnce = make(map[string]ports.ExecutorInfo, len(executors)), true
	for _, info := range executors {
		w.confirmed[info.Executor] = info
	}
	w.mu.Unlock()
	return nil
}

// reannounceTimeout bounds one re-announcement; a turn is waiting behind it.
const reannounceTimeout = 15 * time.Second

// reannounce keeps the Orchestrator's inventory of this host true. What it holds is the last inventory it accepted (confirmed);
// what is true is what a registration would announce now (announcedInventory: the last full probe, minus every withdrawal and
// exclusion since). Any difference is owed to it: an executor gone, a capability lost, a binary or version changed, whatever
// the cause and whether or not the registration that found it reached the Orchestrator. Without the payment the server keeps
// choosing this host for what it cannot run, and each choice ends in a no_send that spends an attempt. The registration is built
// from the last probe, not from a new one, so the ordinary admission of an executor stays what it was. It is called wherever a
// turn is refused for such a reason and after a registration; it sends nothing when confirmed equals the inventory, before the
// first registration was accepted, or while another registration runs (that one, or the next call, pays). A failure is logged and
// the debt stays; the local refusal never depends on it.
func (w *Worker) reannounce(ctx context.Context) {
	w.refreshLoginAnnouncements(ctx)
	if w.cfg.Journal == nil || !w.inventoryOwed() || !w.regMu.TryLock() {
		return
	}
	defer w.regMu.Unlock()
	if !w.inventoryOwed() {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, reannounceTimeout)
	defer cancel()
	if err := w.sendRegistration(ctx, w.announcedInventory()); err != nil {
		w.log.WarnContext(ctx, "announcing the changed inventory failed", slog.Any("error", err))
		return
	}
	w.log.InfoContext(ctx, "announced the changed inventory")
}

// inventoryOwed reports whether the inventory this worker would announce now differs from the one the Orchestrator accepted.
func (w *Worker) inventoryOwed() bool {
	desired := w.announcedInventory()
	w.mu.Lock()
	defer w.mu.Unlock()
	if !w.confirmedOnce {
		return false
	}
	if len(desired) != len(w.confirmed) {
		return true
	}
	for _, info := range desired {
		held, ok := w.confirmed[info.Executor]
		if !ok || !sameExecutorInfo(held, info) {
			return true
		}
	}
	return false
}

// sameExecutorInfo compares two announcements of one executor: the binary, the version and the set of capabilities.
func sameExecutorInfo(a, b ports.ExecutorInfo) bool {
	features := func(info ports.ExecutorInfo) []string {
		var out []string
		_ = json.Unmarshal(info.Capabilities, &out)
		slices.Sort(out)
		return out
	}
	return a.CLIVersion == b.CLIVersion && a.BinaryDigest == b.BinaryDigest && a.VerifiedVersion == b.VerifiedVersion && slices.Equal(features(a), features(b))
}

// announcedInventory is the inventory of the last probe with the Work capabilities each executor holds now: only those earned on
// the very binary and version it announced.
func (w *Worker) announcedInventory() []ports.ExecutorInfo {
	w.mu.Lock()
	defer w.mu.Unlock()
	out := make([]ports.ExecutorInfo, 0, len(w.announced))
	for name, info := range w.announced {
		var features []string
		_ = json.Unmarshal(info.Capabilities, &features)
		features = w.withAssistantHands(w.withWorkCore(features), name, info.BinaryDigest)
		if st := w.workCaps[name]; len(st.caps) > 0 && st.digest == info.BinaryDigest && st.version == info.CLIVersion {
			features = append(features, st.caps...)
		}
		info.Capabilities, _ = json.Marshal(features)
		out = append(out, info)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Executor < out[j].Executor })
	return out
}

// The protected catalogue can list names and serve signed role commands without
// a native shell. Only a successful probe can add native hands for this binary.
func (w *Worker) withAssistantHands(features []string, executor, digest string) []string {
	if !w.cfg.Personal || !slices.Contains(features, loopv1.CapabilityWriteFence) {
		return features
	}
	if w.cfg.AssistantVariablesReady != nil && w.cfg.AssistantVariablesReady() {
		features = append(features, loopv1.CapabilityVariables)
	}
	if w.cfg.AssistantHandsReady != nil && w.cfg.AssistantHandsReady(executor, digest) {
		features = append(features, loopv1.CapabilityHands)
	}
	return features
}

// capsOf returns the capabilities the executor showed at its last probe.
func (w *Worker) capsOf(executor string) (ports.Capabilities, bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	caps, ok := w.caps[executor]
	return caps, ok
}

// Generation returns the current registration generation.
func (w *Worker) Generation() int64 {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.generation
}

func (w *Worker) principal(id string) (ports.PrincipalInfo, bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	p, ok := w.accepted[id]
	return p, ok
}

// ErrJournalRequired prevents execution without a durable dispatch fence.
var ErrJournalRequired = errors.New("durable receipt journal required")

// Run registers, recovers the durable journal and then polls for new work at
// once; persisted receipts are delivered in a background goroutine that keeps
// retrying with backoff while the Orchestrator is unreachable.
func (w *Worker) Run(ctx context.Context) error {
	defer w.stageDispatch.close(w.cfg.StageDropped)
	if w.cfg.Journal == nil {
		return ErrJournalRequired
	}
	for {
		err := w.Register(ctx)
		if err == nil {
			break
		}
		w.log.WarnContext(ctx, "register failed", slog.Any("error", err))
		if !sleep(ctx, w.cfg.Backoff) {
			return nil
		}
	}
	if err := w.cfg.Journal.Recover(ctx); err != nil {
		return err
	}
	if w.workTelegram != nil {
		// A Telegram write of a Work attempt that was granted and never reported is reported as unknown; the host never sends it again.
		w.workTelegram.Recover(ctx)
		defer w.workTelegram.Wait()
	}
	w.sweepAllRestored(ctx)
	w.loadDeliveries()
	// The first replay pass runs before polling, so the Orchestrator learns
	// of interrupted dispatches before new work is taken. Polling waits for
	// that pass at most Config.StartupReplayBudget of wall time: the pass and every
	// later one run in one background goroutine (replayUntilDelivered), so a
	// slow spool or an unreachable Orchestrator never holds polling back and
	// two passes never run at once.
	var wg sync.WaitGroup
	defer wg.Wait()
	firstPass := make(chan struct{})
	wg.Go(func() { w.replayUntilDelivered(ctx, firstPass) })
	budget := time.NewTimer(w.cfg.StartupReplayBudget)
	select {
	case <-firstPass:
	case <-budget.C:
		w.log.WarnContext(ctx, "startup receipt replay still running; polling starts")
	case <-ctx.Done():
	}
	budget.Stop()
	if w.cfg.Commands != nil {
		wg.Go(func() { w.commands(ctx) })
	}
	if w.cfg.WorkCore != nil {
		wg.Go(func() { w.watchWorkCore(ctx) })
	}
	wg.Go(func() { w.sweepHelperFilesPeriodically(ctx) })
	wg.Go(func() { w.deliverJobsPeriodically(ctx) })
	slots := make(chan struct{}, w.cfg.Concurrency)
	// The main loop runs from here on: the journal is recovered and the commands are polled (IMPL-059 B15c).
	w.readyOnce.Do(func() { close(w.ready) })
	for {
		select {
		case slots <- struct{}{}:
		case <-ctx.Done():
			return nil
		}
		// The poll is admitted before it is sent, as a wait: no poll starts while the gate is closed, and a drain cancels
		// an idle poll so that it never holds the drain back (IMPL-059 B15c). A closed gate is waited out, since the drain
		// reopens it or the process ends.
		pollCtx, ticket, err := w.cfg.Gate.EnterPoll(ctx, "turn")
		if err != nil {
			<-slots
			if !sleep(ctx, w.cfg.Backoff) {
				return nil
			}
			continue
		}
		pollTimeout := time.Duration(w.pollTimeoutNS.Load())
		started := time.Now()
		env, ok, err := w.link.Poll(pollCtx)
		// A wait that a drain ended received nothing and is not a failure: the poll starts again once the gate opens.
		ended := pollCtx.Err() != nil && ctx.Err() == nil
		if err != nil || !ok {
			ticket.Leave()
			<-slots
			if ctx.Err() != nil {
				return nil
			}
			if errors.Is(err, orch.ErrHostUpdateRequired) {
				w.waitForUpdate(ctx)
				continue
			}
			if err == nil && !ended && w.commandHint != nil && time.Since(started) < pollTimeout {
				select {
				case w.commandHint <- struct{}{}:
				default:
				}
			}
			if err != nil && !ended {
				w.log.WarnContext(ctx, "poll failed", slog.Any("error", err))
				sleep(ctx, w.cfg.Backoff)
			}
			continue
		}
		w.updateNoted.Store(false)
		// The envelope is received: from here the turn is accepted work, and the drain waits for it.
		ticket.Accept()
		wg.Go(func() {
			defer func() { <-slots }()
			// The ticket travels with the envelope: the turn is accepted work until Handle returns.
			defer ticket.Leave()
			w.Handle(ctx, env)
		})
	}
}

// commands polls the control inbox and runs every claimed command; a
// report is retried until the Orchestrator stored it.
func (w *Worker) commands(ctx context.Context) {
	var wg sync.WaitGroup
	defer wg.Wait()
	var last time.Time
	for {
		if !w.awaitCommands(ctx, last) {
			return
		}
		last = time.Now()
		// The outcome of a turn or an owner's change of the provider logins, here or on the computer, may change which login is announced:
		// the Orchestrator is told within a poll interval, and a turn is never held for it.
		w.reannounce(ctx)
		// A claim waits like a poll (IMPL-059 B15c): a drain cancels it while it has received nothing. Each claimed command is
		// accepted work of its own, admitted under the claim while the claim holds the gate, so the gate cannot refuse it.
		pollCtx, claim, err := w.cfg.Gate.EnterPoll(ctx, "command")
		if err != nil {
			continue
		}
		claimed, err := w.link.PollCommands(pollCtx)
		ended := pollCtx.Err() != nil && ctx.Err() == nil
		if err != nil {
			claim.Leave()
			if errors.Is(err, orch.ErrHostUpdateRequired) {
				w.noteUpdateRequired(ctx)
				continue
			}
			if !ended {
				w.log.WarnContext(ctx, "command poll failed", slog.Any("error", err))
			}
			continue
		}
		if len(claimed) == 0 {
			claim.Leave()
			continue
		}
		claim.Accept()
		for _, cmd := range claimed {
			ticket, _ := w.cfg.Gate.Continue("command")
			wg.Go(func() {
				defer ticket.Leave()
				w.runCommand(ctx, cmd)
			})
		}
		claim.Leave()
	}
}

// noteUpdateRequired tells the owner, once per episode, that this computer runs a release the Orchestrator no longer accepts: the refusal is
// not a lost lease, the host takes no work until it is updated (D-191 item 2, IMPL-084 phase 7 A04).
func (w *Worker) noteUpdateRequired(ctx context.Context) {
	// Both polls can discover a new floor before the feed switches. Keep waking the
	// same rate-limited checker while refused, without blocking either poll.
	select {
	case w.cfg.UpdateWake <- struct{}{}:
	default:
	}
	if w.updateNoted.CompareAndSwap(false, true) {
		w.log.ErrorContext(ctx, "нужно обновление: этот компьютер работает на версии, которую сервер больше не принимает; выполните breans update — до обновления работа не выдаётся (host_update_required)")
	}
}

// waitForUpdate is the pause of the turn poll after the Orchestrator refused the release of the host: it names the reason once and then polls
// at a slow rate, so a host that is updated or whose floor is lowered resumes without a restart and a refused host does not hammer the server.
func (w *Worker) waitForUpdate(ctx context.Context) {
	w.noteUpdateRequired(ctx)
	sleep(ctx, w.cfg.Backoff*30)
}

// awaitCommands waits for the next poll interval or an earlier wake hint.
func (w *Worker) awaitCommands(ctx context.Context, last time.Time) bool {
	t := time.NewTimer(w.cfg.CommandPoll)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
	case <-w.cfg.CommandWake:
	case <-w.commandHint:
		// Bound extra requests even if a peer repeatedly replies immediately.
		if delay := min(w.cfg.CommandPoll, 100*time.Millisecond) - time.Since(last); delay > 0 {
			t.Reset(delay)
			select {
			case <-ctx.Done():
				return false
			case <-w.cfg.CommandWake:
			case <-t.C:
			}
		}
	}
	return true
}

func (w *Worker) runCommand(ctx context.Context, cmd ports.HostCommand) {
	report := func(u ports.HostCommandUpdate) {
		deliver := context.WithoutCancel(ctx)
		for range 10 {
			err := w.link.UpdateCommand(deliver, cmd.ID, u)
			if err == nil || errors.Is(err, orch.ErrNotFound) || errors.Is(err, orch.ErrStaleFence) {
				return
			}
			w.log.WarnContext(ctx, "command report retry", slog.String("command", cmd.ID), slog.Any("error", err))
			time.Sleep(w.cfg.Backoff)
		}
	}
	bounded, cancel := context.WithDeadline(ctx, cmd.ExpiresAt)
	defer cancel()
	w.cfg.Commands.Handle(bounded, cmd, report)
	if cmd.Kind == ports.CommandCredentialActivate {
		// The activated credential is announced under a new generation so
		// the Orchestrator can confirm the pending version (SM-A12 step 7).
		if err := w.Register(context.WithoutCancel(ctx)); err != nil {
			w.log.WarnContext(ctx, "re-registration after activation failed", slog.Any("error", err))
		}
	}
}

// attempt tracks the receipts of one envelope.
type attempt struct {
	// login is the provider login the turn runs on when the computer has a login registry; nil otherwise (IMPL-084 D-192).
	login *loginChoice
	mu    sync.Mutex
	w     *Worker
	env   ports.Envelope
	seq   int
	// unproven is set by the attempt's own goroutine when the launcher could not prove the end of
	// its run: nothing the run may still use is removed afterwards.
	unproven bool
	// helperFolder is the working folder of a computer task's helper (IMPL-085), nil otherwise; keepHelperFolder keeps it after the
	// run when a file the helper left could not be kept elsewhere.
	helperFolder     *orch.WorkspaceProfile
	keepHelperFolder bool
	// job is the long job this helper run is a leg of (D-238), nil for every other turn.
	job *jobLeg
	// workParticipantMayHaveStarted is set before invoking the provider adapter. Adapter ErrNotStarted can be inferred
	// after a CLI exit, so it is not proof that no process launched. Absence of native calls is not such proof either.
	workParticipantMayHaveStarted bool
	// workSchemaKind is the action schema the work core froze a Work attempt with, read when the binding was opened; empty for any other turn and
	// for a core that tells none. The tools of the attempt are started from it.
	workSchemaKind string
	// workRoleImages is set when the work core said, as the binding was opened, that the role of the attempt holds a tool that returns a PNG
	// (ImageOutputVersion 1); workFiles when the participant server of the attempt serves the files of the Work. Both are read once, before
	// the session of the turn is decided, and the tools of the turn are started from them.
	workRoleImages bool
	workTrial      bool
	workFiles      bool
	// workLead is set for the representative of the Work and workEngineer while the Work has the engineering contract, as the work core said when
	// the binding was opened; what the tools offer to return or to stop follows them (D-246).
	workLead, workEngineer bool
	// task is the session of a task the turn holds (IMPL-072 A1); nil for every other turn.
	task *taskTurn
	// taken is when this host took the attempt; the stages of a Work turn count from it.
	taken time.Time
	// workspace is the folder profile of a Work turn and pin the identity of its checked folder; both are nil for any other turn.
	workspace *orch.WorkspaceProfile
	pin       *folderPin
	// trace is the parent of the attempt's request, taken from the envelope when it is well formed; empty otherwise (IMPL-083 F20).
	trace string
	// local is the local lane's record of this attempt (IMPL-083 phase 4 block R); nil on the Bridge path, which journals the attempt
	// and sends its receipts to the Orchestrator.
	local *localAttempt
	// f5 is the shared-loop Discussion handout of the attempt (IMPL-083 phase 5 H); nil for every other attempt.
	pub *ports.DiscussionHandout
}

func (a *attempt) send(ctx context.Context, kind orch.ReceiptKind, body any) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if f, ok := body.(failure); ok {
		if a.env.Payload.LoopParent != nil {
			f.ReadForeign = new(true)
		}
		if a.job != nil && f.RanMS == nil {
			f.RanMS = a.job.ran
		}
		body = f
	}
	raw, err := json.Marshal(body)
	if err != nil {
		raw = []byte("{}")
	}
	// Check only data-bearing payloads. Control and usage receipts consist of
	// protocol codes and counters. A protected value can itself match a JSON key.
	if a.w.Protected != nil && a.w.Protected.Active() {
		switch kind {
		case orch.ReceiptProgress:
			if a.w.Protected.Contains(raw) {
				return nil
			}
		case orch.ReceiptResult:
			if a.w.Protected.Contains(raw) {
				kind = orch.ReceiptError
				raw, _ = json.Marshal(failure{Code: "executor_error", ReadForeign: new(true)})
			}
		case orch.ReceiptError, orch.ReceiptNoSend, orch.ReceiptCancelled:
			if f, ok := body.(failure); ok && a.w.Protected.Contains([]byte(f.Message)) {
				f.Message = ""
				raw, _ = json.Marshal(f)
			}
		}
	}
	a.seq++
	r := orch.Receipt{AttemptID: a.env.AttemptID, Kind: kind, Seq: a.seq, Fence: a.env.Fence, Body: raw, Trace: a.trace}
	if a.local != nil {
		a.local.receipts = append(a.local.receipts, r)
		return nil
	}
	if a.w.cfg.Journal == nil {
		a.w.log.ErrorContext(ctx, "receipt journal unavailable")
		return ErrJournalRequired
	}
	deliver := context.WithoutCancel(ctx)
	if err := a.w.cfg.Journal.Put(deliver, r); err != nil {
		a.w.log.ErrorContext(ctx, "receipt persistence failed", slog.String("attempt", r.AttemptID), slog.Any("error", err))
		return err
	}
	if err := a.w.deliver(deliver, r); err != nil {
		a.w.log.WarnContext(ctx, "receipt retained for replay", slog.String("attempt", r.AttemptID), slog.Any("error", err))
	}
	return nil
}

// dispatch fsyncs the possible-send marker and takes the Orchestrator's dispatching acknowledgement before the spawn. It reports
// false when the attempt ends here; the no_send receipt is sent first when the ack was lost, since nothing was spawned.
func (a *attempt) dispatch(ctx context.Context) bool {
	w := a.w
	if err := w.cfg.Journal.Dispatch(ctx, a.env.AttemptID, a.env.Fence); err != nil {
		w.log.ErrorContext(ctx, "dispatch marker failed", slog.Any("error", err))
		return false
	}
	if err := w.link.Dispatching(ctx, a.env.AttemptID, a.env.Fence); err != nil {
		w.log.WarnContext(ctx, "dispatching ack refused", slog.String("attempt", a.env.AttemptID), slog.Any("error", err))
		if !errors.Is(err, orch.ErrStaleFence) {
			// The ack may have committed with its answer lost; the CLI was
			// never spawned, so the proof is no_send, not a lease expiry.
			_ = a.send(ctx, orch.ReceiptNoSend, failure{Code: "dispatching_ack_lost"})
		}
		return false
	}
	return true
}

// defaultStartupReplayBudget bounds how long polling waits for the first
// replay pass; a pass still running then finishes in the background.
const defaultStartupReplayBudget = 10 * time.Second

// replayCeiling bounds the wait between replays while the Orchestrator is
// unreachable. Receipts stay in the journal until accepted or refused.
const replayCeiling = 30 * time.Second

// nextReplayDelay doubles the wait after a failed replay, never below base
// and never above replayCeiling (or base, when base is larger).
func nextReplayDelay(current, base time.Duration) time.Duration {
	return min(max(current, base)*2, max(base, replayCeiling))
}

// replayUntilDelivered retries durable receipts with capped exponential
// backoff between 1 s and [replayCeiling]. The first pass starts at once and
// closes firstPass when it ends, delivered or not; a successful pass resets
// the wait to the base interval. It runs in its own goroutine, so a failing
// or slow replay never delays the poll loops.
func (w *Worker) replayUntilDelivered(ctx context.Context, firstPass chan<- struct{}) {
	base := min(max(w.cfg.Backoff, time.Second), replayCeiling)
	delay := base
	first := true
	timer := time.NewTimer(0)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			if first {
				close(firstPass)
			}
			return
		case <-timer.C:
		}
		err := w.Replay(ctx)
		if first {
			close(firstPass)
			first = false
		}
		if err != nil {
			delay = nextReplayDelay(delay, base)
			w.log.WarnContext(ctx, "receipt replay failed", slog.Any("error", err), slog.Duration("retry_in", delay))
		} else {
			delay = base
		}
		timer.Reset(delay)
	}
}

// Replay retries durable pending receipts; it never invokes an executor. An
// undelivered receipt holds back only the later receipts of its own attempt,
// which must keep their order; other attempts are still delivered.
func (w *Worker) Replay(ctx context.Context) error {
	if w.cfg.Journal == nil {
		return ErrJournalRequired
	}
	pending, err := w.cfg.Journal.Pending(ctx)
	if err != nil {
		return err
	}
	var failed error
	blocked := map[string]bool{}
	for _, r := range pending {
		if blocked[r.AttemptID] {
			continue
		}
		if err := w.deliver(ctx, r); err != nil {
			blocked[r.AttemptID] = true
			failed = errors.Join(failed, err)
		}
	}
	return failed
}

// deliver acknowledges a receipt once the Orchestrator stored it or refused
// it explicitly: a stale fence or an unknown attempt has nothing left to apply.
// Any other error keeps the receipt in the journal for the next replay.
func (w *Worker) deliver(ctx context.Context, r orch.Receipt) error {
	err := w.link.Receipts(ctx, r.AttemptID, []orch.Receipt{r})
	if err != nil && !errors.Is(err, orch.ErrStaleFence) && !errors.Is(err, orch.ErrNotFound) {
		return err
	}
	if r.Kind == orch.ReceiptResult {
		if err := w.settleJob(r.AttemptID, err == nil); err != nil {
			return err
		}
	}
	return w.cfg.Journal.Ack(ctx, r)
}

type failure struct {
	Code    string `json:"code"`
	Message string `json:"message,omitempty"`
	NoSend  bool   `json:"noSend,omitempty"`
	// ComputerJobRunReport records an interrupted helper run and any measured runtime.
	loopv1.ComputerJobRunReport
}

// refuse names the no_send reason of an envelope that must not run: the
// binding checks of SM-A10 step 6 come before any executor lookup.
func (w *Worker) refuse(ctx context.Context, env ports.Envelope) string {
	if env.PrincipalID == "" {
		return "envelope_incompatible"
	}
	p, ok := w.principal(env.PrincipalID)
	switch {
	case !ok:
		return "principal_not_accepted"
	case !slices.Contains(p.Executors, env.Executor):
		return "principal_executor_mismatch"
	case p.CredentialVersion == wire.RelayOnlyVersion && !ownKeyRoute(env):
		return "credential_missing"
	case p.AuthMode == "cli_login" && p.CredentialVersion == "":
		// No login yet: a --version probe is not a connection (SM-A10 step 1).
		return "credential_missing"
	case env.CredentialVersion != p.CredentialVersion:
		return "credential_version_mismatch"
	case env.HostGeneration != w.Generation():
		return "host_generation_mismatch"
	}
	if w.cfg.Credentials != nil && !wire.APIExecutor(p.Provider) {
		current, err := w.cfg.Credentials.Version(ctx, env.PrincipalID)
		if err != nil || current != env.CredentialVersion {
			return "credential_version_mismatch"
		}
		// A folder whose last CLI was not proven stopped takes no turn: the turn is
		// refused before dispatch, so it is provably unsent (D-92 item 9).
		if gate, ok := w.cfg.Credentials.(RecoveryGate); ok && p.AuthMode == "cli_login" && !ownKeyRoute(env) {
			if err := gate.Gate(ctx, env.PrincipalID); err != nil {
				return "credential_recovery_hold"
			}
		}
	}
	return authorityRefusal(env, p)
}

func authorityRefusal(env ports.Envelope, p ports.PrincipalInfo) string {
	a, route := env.Authority, env.SelectedRoute
	if a != nil && a.RequiresRuntimeAuthority() && (a.Runtime == nil || a.Runtime.PolicyVersion != 1) {
		return "runtime_authority_missing"
	}
	if a == nil || route == nil || a.Validate() != nil || !route.Valid() {
		return "provider_authority_missing"
	}
	allowed := slices.Contains(a.AllowedRoutes, *route)
	if !allowed || route.PrincipalID != env.PrincipalID || route.CredentialVersion != env.CredentialVersion ||
		route.Provider != p.Provider || route.AuthKind != p.AuthMode || route.Executor != env.Executor || route.Model != env.Model {
		return "provider_route_mismatch"
	}
	if a.RequiresRuntimeAuthority() {
		runtime := a.Runtime
		if runtime.Executor != env.Executor || runtime.Model != env.Model || runtime.Effort != env.Effort {
			return "runtime_authority_mismatch"
		}
		// ProviderAuthority.Validate already verifies that the signed runtime's
		// personal flag matches the canonical catalogue policy. Keep the host
		// dependent on the orchestration boundary, not on the agent domain.
		if runtime.PersonalRuntimeAuthorized && (wire.RouteKindOf(route.ConnectionID) != wire.RoutePersonal ||
			a.PersonalHostID == "" || route.ConnectionID != wire.PersonalConnectionPrefix+a.PersonalHostID ||
			route.ConnectionGeneration != a.PersonalWorkerGeneration || route.CredentialOwnerID != a.BudgetOwnerID) {
			return "personal_runtime_authority_required"
		}
	}
	// A start carries the complete canonical input and no native reference. A
	// resume carries only a delta over the covered revision in LogicalRevision
	// and the Orchestrator-accepted sealed reference; files are checked later.
	start := env.Mode == ports.ModeStart && env.Payload.ContextMode == "reconstruct" && (env.Session == nil || env.Session.NativeHandle == "")
	resume := env.Mode == ports.ModeResume && env.Payload.ContextMode == "delta" && env.Session != nil &&
		(contextstate.NativeReference{ManifestDigest: env.Session.NativeHandle}).Valid() &&
		env.Payload.LogicalRevision != "" && env.Payload.LogicalRevision != env.Payload.ContextRevisionID
	if (!start && !resume) || env.Payload.WantResume {
		return "context_mode_unsupported"
	}
	if env.Payload.ContextRevisionID == "" || env.Payload.ContextRevisionID != a.ContextRevisionID || env.Payload.ContextManifestDigest != a.ContextManifestDigest ||
		env.Payload.ContextVisibilityEpoch != a.VisibilityEpoch || env.Payload.ContextInputBytes <= 0 ||
		env.Payload.ContextInputBytes > a.Bounds.MaxInputBytes || env.Limits.TimeoutMS <= 0 || env.Limits.TimeoutMS > a.Bounds.DurationMS ||
		(env.Payload.ContextTokenEstimate != nil && (*env.Payload.ContextTokenEstimate < 0 || *env.Payload.ContextTokenEstimate > a.Bounds.InputTokens)) {
		return "context_authority_mismatch"
	}
	if a.Bounds.Exact {
		return "exact_budget_unsupported"
	}
	return ""
}

func effectiveEffort(env ports.Envelope) string {
	if env.Authority != nil && env.Authority.RequiresRuntimeAuthority() && env.Authority.Runtime != nil && env.Authority.Runtime.PolicyVersion == 1 {
		return env.Authority.Runtime.Effort
	}
	return orchv1.ClampEffort(env.Effort)
}

// remoteParent returns ctx whose span is the remote parent that traceparent names. A span ctx carries is cleared first, and an empty or
// malformed traceparent leaves ctx without a span (IMPL-083 F20).
func remoteParent(ctx context.Context, traceparent string) context.Context {
	ctx = trace.ContextWithSpanContext(ctx, trace.SpanContext{})
	if traceparent == "" {
		return ctx
	}
	return propagation.TraceContext{}.Extract(ctx, propagation.MapCarrier{"traceparent": traceparent})
}

// traceparentOf returns the W3C traceparent of the span in ctx, or "" when ctx has no valid span.
func traceparentOf(ctx context.Context) string {
	if !trace.SpanContextFromContext(ctx).IsValid() {
		return ""
	}
	carrier := propagation.MapCarrier{}
	propagation.TraceContext{}.Inject(ctx, carrier)
	return carrier.Get("traceparent")
}

// begin fences the attempt in the Bridge's durable journal and reports whether this run starts it. A replayed attempt is answered
// from the journal instead.
func (w *Worker) begin(ctx context.Context, env ports.Envelope) bool {
	if w.cfg.Journal == nil {
		w.log.ErrorContext(ctx, "dispatch refused: durable receipt journal required")
		return false
	}
	started, err := w.cfg.Journal.Begin(ctx, env.AttemptID, env.Fence)
	if err != nil {
		w.log.ErrorContext(ctx, "execution fence failed", slog.Any("error", err))
		return false
	}
	if !started {
		if err = w.Replay(ctx); err != nil {
			w.log.WarnContext(ctx, "duplicate attempt replay failed", slog.Any("error", err))
		}
		return false
	}
	return true
}

// Handle runs one envelope to a terminal receipt. Every check before the
// dispatching ack ends in no_send; after the ack a failure is reported as a
// possible send.
func (w *Worker) Handle(ctx context.Context, env ports.Envelope) {
	w.handle(ctx, env, nil)
}

// handle runs one envelope through the pipeline of the attempt. A nil local is the Bridge path. A non-nil local is the local lane
// (IMPL-083 phase 4 block R): the same checks and the same provider run, with the receipts kept for the terminal of the attempt.
func (w *Worker) handle(ctx context.Context, env ports.Envelope, local *localAttempt) {
	// The envelope's trace is the only parent of this attempt: a span the caller left in ctx is cleared first, and an empty or
	// malformed trace leaves the attempt without a parent (IMPL-083 F20).
	ctx = remoteParent(ctx, env.Trace)
	a := &attempt{w: w, env: env, trace: traceparentOf(ctx), taken: w.cfg.Now(), local: local, pub: env.Discussion}
	if local != nil {
		local.run = a
	}
	if local == nil && !w.begin(ctx, env) {
		return
	}
	// A shared-loop Discussion attempt runs only fresh and under an F5 link; anything else is refused unsent (IMPL-083 phase 5 H).
	if env.Discussion != nil {
		if code := w.refusal(env); code != "" {
			_ = a.send(ctx, orch.ReceiptNoSend, failure{Code: code})
			return
		}
	}
	if code := w.refuse(ctx, env); code != "" {
		if err := a.send(ctx, orch.ReceiptNoSend, failure{Code: code}); err != nil {
			return
		}
		return
	}
	if env.Authority != nil && env.Authority.Origin == "task" {
		w.handleInstrumental(ctx, a)
		return
	}
	if parent := env.Payload.LoopParent; parent != nil &&
		(!parent.Valid() || !env.Payload.NoSessionPersistence || env.Session != nil || env.Payload.WorkSession != nil || env.Payload.WorkAttempt != nil) {
		_ = a.send(ctx, orch.ReceiptNoSend, failure{Code: "invalid_helper_dispatch"})
		return
	}
	exec, caps, login, ok := w.chooseLogin(ctx, env)
	a.login = login
	switch {
	case !ok:
		code := "executor_unavailable"
		switch {
		case login != nil && login.closed:
			// The turn came back from a switch and its circle of logins is closed: a final no_send with the cause (IMPL-087 F02, F05).
			code = login.closedCode()
			login.endCircle()
		case w.loginsBlocked(env.Executor):
			// Every login waits for the owner: the cause reaches the person before any reannouncement could withdraw the executor.
			code = closedCode(w.cfg.Logins, env.Executor, nil, w.cfg.Now())
		default:
			// An executor the last probe left out may still be listed by the Orchestrator, if that registration did not reach it.
			a.reannounce(ctx)
		}
		if err := a.send(ctx, orch.ReceiptNoSend, failure{Code: code}); err != nil {
			return
		}
		return
	case ownKeyRoute(env) && w.cfg.ProviderKeys == nil:
		if err := a.send(ctx, orch.ReceiptNoSend, failure{Code: "own_key_unsupported"}); err != nil {
			return
		}
		return
	case env.Tools != "none" && env.Tools != producttools.Catalog && env.Tools != producttools.RichCheckPolicy && env.Tools != producttools.FactsPolicy:
		if err := a.send(ctx, orch.ReceiptNoSend, failure{Code: "tools_not_allowed"}); err != nil {
			return
		}
		return
	case env.Permit.AttemptID != env.AttemptID || len(env.SpecDigest) == 0 || !bytes.Equal(env.Permit.SpecDigest, env.SpecDigest):
		// MSA-A01 step 6: no dispatch without the permit of this attempt and spec.
		if err := a.send(ctx, orch.ReceiptNoSend, failure{Code: "permit_mismatch"}); err != nil {
			return
		}
		return
	}
	if env.Tools == producttools.Catalog {
		if _, ok := w.link.(ports.ToolLink); !ok || w.cfg.ToolServers == nil {
			if err := a.send(ctx, orch.ReceiptNoSend, failure{Code: "product_tools_unavailable"}); err != nil {
				return
			}
			return
		}
	}
	current, err := exec.Probe(ctx)
	if err != nil || current.BinaryDigest != caps.BinaryDigest || current.Blocked != "" {
		// A changed or blocked binary withdraws what its probe earned (item 12): no later turn is let through on the old
		// probe, and the next registration announces the folder and MCP capabilities again only after a new probe. A Work
		// grant is refused with the capability code, because the capability it relied on is gone.
		w.withdrawWork(env.Executor)
		// The probe this host holds is replaced by the one of the binary it runs now before the turn is refused, so the next turn is
		// judged against the new binary: a changed CLI costs one refusal, not one per turn until the next registration.
		w.refreshProbe(ctx, env.Executor, current)
		a.reannounce(ctx)
		code := "binary_mismatch"
		if env.Authority != nil && env.Authority.HasWorkGrant() {
			code = codeCapabilityMissing
		}
		if err := a.send(ctx, orch.ReceiptNoSend, failure{Code: code}); err != nil {
			return
		}
		return
	}
	if orch.CrossPersonRun(env.Authority, env.SelectedRoute) && !w.crossPersonReady(env.Executor, current.CLIVersion) {
		// Another person's run needs the personal deny profile, which this host applies only for an announced
		// executor on an allow-listed binary (D-92 item 8). Nothing is spawned, so the refusal is provably unsent.
		// The owner's own runs are never refused for it.
		if err := a.send(ctx, orch.ReceiptNoSend, failure{Code: "resource_unavailable"}); err != nil {
			return
		}
		return
	}
	if local != nil {
		if ctx.Err() != nil {
			return // cancelled before the dispatch: nothing started, and the terminal of the attempt reads the cancel
		}
	} else if _, err := w.link.Heartbeat(ctx, env.AttemptID, env.Fence); err != nil {
		w.log.WarnContext(ctx, "fence refused before dispatch", slog.String("attempt", env.AttemptID), slog.Any("error", err))
		return // stale: another owner exists or the attempt was cancelled
	}
	turn, err := w.turn(env)
	if err != nil {
		if err := a.send(ctx, orch.ReceiptNoSend, failure{Code: "workspace_unavailable"}); err != nil {
			return
		}
		return
	}
	if code := w.workParticipantCapability(env, caps); code != "" {
		if err := a.send(ctx, orch.ReceiptNoSend, failure{Code: code}); err != nil {
			return
		}
		return
	}
	if code := w.personalRoleCapability(env, caps); code != "" {
		if err := a.send(ctx, orch.ReceiptNoSend, failure{Code: code}); err != nil {
			return
		}
		return
	}
	project, trial := false, false
	if env.Payload.WorkAttempt != nil {
		// Opening can commit at the local core before its reply is lost. Revoke this binding on every return, including an
		// unknown open outcome; revocation never serves as proof that the CLI ended.
		defer func() { w.closeWorkParticipant(ctx, env, !a.workParticipantMayHaveStarted) }()
		opened, err := w.openWorkParticipant(ctx, env)
		a.workSchemaKind, a.workRoleImages = opened.SchemaKind, opened.RoleImageOutput
		a.workLead, a.workEngineer = opened.Lead, opened.Engineer
		if err != nil {
			if err := a.send(ctx, orch.ReceiptNoSend, failure{Code: "work_skills_unavailable"}); err != nil {
				return
			}
			return
		}
		project, trial = opened.ProjectWorkspace, opened.Trial
		a.workTrial = trial
		if trial {
			a.workRoleImages = false
			env.Payload.AllowWebSearch = false
		}
		turn.UserPrompt = appendWorkParticipantNotices(turn.UserPrompt, opened.Notices)
		_, takesFiles := w.cfg.WorkParticipantTools.(ports.WorkFilesToolServerFactory)
		a.workFiles = !trial && takesFiles && w.workFilesOut()
		// Decided before the session of the turn: a turn that can see an image keeps no CLI session (D-156 point 6), so it never resumes one.
		turn.WorkToolImages = w.workToolImages(a, env)
	}
	// The native binding must be open before the workspace can prepare the attempt's box.
	// All conditions of a Work grant still apply before any CLI starts (D-113 item 13).
	workspace, pin, code := w.workTurn(ctx, env, &turn, exec, current, project)
	if code != "" {
		a.reannounce(ctx)
		if err := a.send(ctx, orch.ReceiptNoSend, failure{Code: code}); err != nil {
			return
		}
		return
	}
	if trial && workspace != nil {
		workspace.MCP = nil
	}
	a.workspace, a.pin = workspace, pin
	if pin != nil {
		defer pin.Close()
	}
	if workspace == nil {
		// A helper of a computer task works in a folder of its own run under the Work folder profile (IMPL-085, D-195 item 12).
		job, code := w.beginJob(ctx, env)
		if code != "" {
			_ = a.send(ctx, orch.ReceiptNoSend, failure{Code: code})
			return
		}
		a.job = job
		defer func() { job.finish(!a.unproven) }()
		helperWS, note := w.helperWorkspace(env, turn, exec, job)
		if job != nil && helperWS == nil {
			// A leg without the folder of its job would start the work anew.
			_ = a.send(ctx, orch.ReceiptNoSend, failure{Code: "workspace_unavailable"})
			return
		}
		turn.SystemPrompt += note
		if helperWS != nil {
			a.workspace, a.helperFolder = helperWS, helperWS
			defer func() {
				// A run whose stop is not proven may still write there, and a file that could not be kept elsewhere is still there:
				// the folder stays.
				if !a.unproven && !a.keepHelperFolder {
					removeHelperWorkspace(helperWS, job)
				}
			}()
		}
	}
	// Fetched images are per turn; the session workdir outlives them.
	attachments := filepath.Join(turn.Workdir, ".attachments", filepath.Base(env.AttemptID))
	defer func() {
		// A turn whose stop is not proven may still read its attachments: they stay.
		if !a.unproven {
			_ = os.RemoveAll(attachments) // best-effort cleanup of turn files
		}
	}()
	if env.Payload.WorkAttempt != nil {
		// The files of the messages the layer of this turn shows: copies of the delivered ones in the session of the turn, and the
		// images of the incoming message for the model (IMPL-071 P7, stage 4). A file that cannot be staged stays readable by id.
		files := w.turnFiles().Stage(ctx, env, a.workspace, attachments, env.Authority.Bounds.MaxInputBytes-inputBytes(turn))
		defer func() {
			// The copies are the turn's: while its stop is not proven they stay.
			if !a.unproven {
				files.Release()
			}
		}()
		turn.UserPrompt = appendWorkFilesNote(turn.UserPrompt, files.Note)
		turn.Prepared = append(turn.Prepared, files.Prepared...)
	}
	if code := w.refuse(ctx, env); code != "" {
		if err := a.send(ctx, orch.ReceiptNoSend, failure{Code: code}); err != nil {
			return
		}
		return
	}
	if inputBytes(turn) > env.Authority.Bounds.MaxInputBytes {
		if err := a.send(ctx, orch.ReceiptNoSend, failure{Code: "input_byte_limit"}); err != nil {
			return
		}
		return
	}
	continuation, release := w.continuation(ctx, env, exec, caps, &turn)
	defer func() {
		// The restored copy is the workdir of the turn: while its stop is not proven it stays.
		if !a.unproven {
			release()
		}
	}()
	if continuation.Outcome == contextstate.ContinuationBlocked {
		// A delta without a verified compatible basis is never imitated.
		if err := a.send(ctx, orch.ReceiptNoSend, failure{Code: "continuation_blocked", Message: continuation.Reason}); err != nil {
			return
		}
		return
	}
	cleanup := func() bool { return true }
	if principal, _ := w.principal(env.PrincipalID); principal.AuthMode == "cli_login" && !ownKeyRoute(env) {
		var code string
		cleanup, code = w.loginRun(ctx, env, &turn, a)
		defer cleanup()
		if code != "" {
			if err := a.send(ctx, orch.ReceiptNoSend, failure{Code: code}); err != nil {
				return
			}
			return
		}
	}
	// The session of a task (IMPL-072 A1): held and judged after the login is bound, so the journal of a bound login is known.
	task, taskCode := w.beginTaskOn(ctx, env, exec, caps, &turn, a.login)
	if taskCode != "" {
		if err := a.send(ctx, orch.ReceiptNoSend, failure{Code: taskCode}); err != nil {
			return
		}
		return
	}
	defer func() { task.finish(!a.unproven) }()
	if task != nil {
		a.task = task
		continuation = task.outcome()
	}
	// The possible-send marker is fsynced before the acknowledgement or spawn. The local lane has its WriteIntent for this instead.
	if local == nil && !a.dispatch(ctx) {
		return
	}
	if marker, ok := w.cfg.Journal.(ports.TurnProofJournal); ok && local == nil && w.cfg.Personal {
		// No launcher tells the journal of the CLI here. The mark comes before the spawn, so after a crash the next start, which ends the
		// process groups of this one first, can say that the turn is over (D-238).
		if err := marker.MarkTurn(ctx, env.AttemptID, env.Fence, env.PrincipalID); err != nil {
			w.log.ErrorContext(ctx, "turn not marked", slog.String("attempt", env.AttemptID), slog.Any("error", err))
			_ = a.send(ctx, orch.ReceiptNoSend, failure{Code: "turn_not_marked"})
			return
		}
	}
	if ownKeyRoute(env) {
		// Nothing is spawned yet, so a refused reveal still proves no_send.
		secret, code := w.revealOwnKey(ctx, env)
		if code != "" {
			if err := a.send(ctx, orch.ReceiptNoSend, failure{Code: code}); err != nil {
				return
			}
			return
		}
		turn.ProviderAPIKey = secret
	}
	if len(env.Payload.Attachments) > 0 {
		// Attachment bytes leave their owner only for an acknowledged attempt,
		// whose admission the owner (or personal artifact proxy) re-checks.
		// Nothing is spawned yet, so a refusal below still proves no_send.
		turn.Prepared = append(turn.Prepared, w.prepareAttachments(ctx, env.Payload.Attachments, attachments, env.Authority.Bounds.MaxInputBytes-inputBytes(turn))...)
		if code := w.refuse(ctx, env); code != "" {
			if err := a.send(ctx, orch.ReceiptNoSend, failure{Code: code}); err != nil {
				return
			}
			return
		}
		if inputBytes(turn) > env.Authority.Bounds.MaxInputBytes {
			if err := a.send(ctx, orch.ReceiptNoSend, failure{Code: "input_byte_limit"}); err != nil {
				return
			}
			return
		}
	}
	w.execute(ctx, a, exec, turn, continuation)
	if env.Session == nil && a.task == nil && !a.unproven {
		// A turn without a session binding leaves nothing to resume. A turn whose stop is not proven
		// leaves everything where it is: its CLI may still run in it. The attempt CLI folder is
		// root:agent with agent-private folders in it: the launcher removes it first, and the root
		// goes only if that succeeded (a refusal means a live record names the root: try again at
		// the next sweep, with the root in place).
		if cleanup() {
			if a.keepHelperFolder {
				// A file is still in the helper's folder and the result names it there: that folder alone stays, for the sweep.
				trimToHelperFolder(filepath.Dir(turn.Workdir))
			} else {
				_ = os.RemoveAll(filepath.Dir(turn.Workdir))
			}
		}
	}
}

func (w *Worker) execute(ctx context.Context, a *attempt, exec ports.CLIExecutor, turn ports.Turn, continuation contextstate.Continuation) {
	env := a.env
	if w.cfg.KeepAwake != nil && !wire.APIExecutor(env.Executor) {
		defer w.cfg.KeepAwake()()
	}
	protected := protectedRoleProfile(env)
	computerUseAllowed := w.cfg.Personal && !protected
	runCtx, cancel := context.WithCancelCause(ctx)
	var imageUsage nativeImageUsage
	defer cancel(nil)
	if turn.Timeout > 0 {
		var stopTimer context.CancelFunc
		runCtx, stopTimer = context.WithTimeout(runCtx, turn.Timeout)
		defer stopTimer()
	}
	var reads helperReads
	if parent := env.Payload.LoopParent; parent != nil {
		if w.cfg.NoteHelperPrivateRead != nil {
			reads.privateRead = func() { w.cfg.NoteHelperPrivateRead(parent) }
		}
		if a.helperFolder != nil {
			reads.folder = a.helperFolder.Folder
		}
		if len(env.Payload.Attachments) > 0 {
			reads.privateFile()
		}
		turn.HelperReads = &reads
	}
	if env.Payload.PersonalRole != nil && len(env.Payload.PersonalRole.Tools) > 0 {
		grant := env.Payload.PersonalRole
		link, ok := w.link.(ports.PersonalRoleToolLink)
		if !ok || w.cfg.PersonalRoleTools == nil || w.cfg.PersonalRoleRunner == nil {
			if err := a.send(ctx, orch.ReceiptNoSend, failure{Code: "personal_role_tools_unavailable"}); err != nil {
				return
			}
			return
		}
		attemptTrace := trace.SpanContextFromContext(runCtx)
		roleDir := turn.Workdir
		if a.workspace != nil && env.Payload.LoopParent != nil {
			// The commands of a helper with a working folder run in that folder, so what they make is there for the helper (IMPL-085).
			roleDir = a.workspace.Folder
		}
		server, err := w.cfg.PersonalRoleTools.StartPersonalRole(runCtx, slices.Clone(grant.Tools), func(callCtx context.Context, call ports.PersonalRoleToolCall) (ports.PersonalRoleToolResult, error) {
			if turn.HelperReads != nil {
				// Capture earlier reads before counting this command as an outside source.
				callCtx = context.WithValue(callCtx, variableReadKey{}, reads.foreign.Swap(true))
			}
			callCtx = trace.ContextWithSpanContext(callCtx, attemptTrace)
			if a.helperFolder != nil {
				// The commands a skill gives run in the helper's folder as Work runs a role command (IMPL-085 review F02).
				callCtx = withHelperPlace(callCtx, helperPlace{Folder: a.helperFolder.Folder, TurnDir: a.helperFolder.Session})
			}
			return w.callPersonalRoleTool(callCtx, cancel, link, env, roleDir, call)
		})
		if err != nil {
			if err := a.send(ctx, orch.ReceiptNoSend, failure{Code: "personal_role_tools_unavailable"}); err != nil {
				return
			}
			return
		}
		defer server.Close() //nolint:errcheck // attempt-scoped loopback role tool server
		turn.PersonalRoleMCPAddress, turn.PersonalRoleMCPToken = server.Address(), server.Token()
		turn.PersonalRoleTools = slices.Clone(grant.Tools)
		// A role that may look at the owner's windows may also operate them through Computer Use (D-155, D-187 item 7).
		if computerUseAllowed && slices.ContainsFunc(grant.Tools, func(tool orchv1.PersonalRoleTool) bool { return tool.ImageOutputVersion != 0 }) {
			turn.ComputerUseCommand = w.cfg.ComputerUseCommand
		}
	}
	if a.local != nil {
		// A local turn offers its frozen representative actions and the connector read through its assistant server.
		server, code := w.localAssistantServer(runCtx, a, env)
		if code != "" {
			if err := a.send(ctx, orch.ReceiptNoSend, failure{Code: code}); err != nil {
				return
			}
			return
		}
		defer server.Close() //nolint:errcheck // attempt-scoped loopback assistant server
		if err := a.local.beginNativeTurn(); err != nil {
			// Without a recorded turn identity no action of the turn could be accepted, so the CLI is not spawned.
			_ = a.send(ctx, orch.ReceiptNoSend, failure{Code: "native_turn_unrecorded"})
			return
		}
		turn.AssistantMCPAddress, turn.AssistantMCPToken = server.Address(), server.Token()
		turn.AssistantTools = w.cfg.LocalAssistant.toolNames(a.local.tools)
	} else if env.Payload.WorkAttempt != nil {
		fileFactory, factoryTakesFiles := w.cfg.WorkParticipantTools.(ports.WorkFilesToolServerFactory)
		filesOn := factoryTakesFiles && a.workFiles
		images := turn.WorkToolImages
		imageTurn := ports.Turn{
			Principal: turn.Principal, ProviderAPIKey: turn.ProviderAPIKey, Env: turn.Env, Home: turn.Home,
			Model: turn.Model, Effort: turn.Effort, LoginBind: turn.LoginBind, WorkspaceProbeDigest: turn.WorkspaceProbeDigest,
		}
		imageExecutor, nativeImages := exec.(ports.NativeImageExecutor)
		caps, _ := w.capsOf(env.Executor)
		workCore := w.workCoreState()
		nativeProtocol := workCore.NativeImageGeneration && (env.Executor == "codex" || env.Executor == "gemini")
		nativeImages = nativeImages && nativeProtocol && slices.Contains(caps.Features, ports.NativeImageFeature)
		legacyImages := !nativeProtocol && workCore.ImageGeneration
		roleToolCall := func(callCtx context.Context, tool ports.WorkRoleToolCall) (ports.WorkParticipantResponse, error) {
			if tool.Name == workskillv1.GenerateImageTool && !a.workTrial {
				if !filesOn {
					return workImageUnavailable("This Work turn cannot attach generated files."), nil
				}
				if nativeImages {
					return w.workNativeImage(callCtx, runCtx, imageExecutor, imageTurn, env, roleToolTurnDir(a.workspace), tool, &imageUsage)
				}
				if !legacyImages {
					return workImageUnavailable("The selected provider route cannot generate a native image."), nil
				}
			}
			resp, err := w.callWorkRoleTool(callCtx, env, roleToolTurnDir(a.workspace), tool)
			return withoutUnadmittedImage(resp, images), err
		}
		call := func(callCtx context.Context, call ports.WorkParticipantCall) (ports.WorkParticipantResponse, error) {
			// The files an agent attaches are read and copied here, where the store is, before the work core sees the action.
			call, refusal := w.turnFiles().ResolveFiles(callCtx, env, a.workspace, filesOn, call)
			if refusal != nil {
				return *refusal, nil
			}
			// What the work core stores (a staged handoff, a message) holds no image data a turn that could see one echoed (D-156 point 6).
			call = withoutImageArgs(call, images)
			resp, err := w.callWorkParticipant(callCtx, env, call)
			if err != nil {
				return resp, err
			}
			// The bytes of a file are on this computer: the work core only says whether the participant may read it.
			return withoutUnadmittedImage(w.turnFiles().readBytes(callCtx, runCtx, env, call, resp), images), nil
		}
		var server ports.WorkParticipantToolSession
		var err error
		// The actions of the journal of decisions are offered to an attempt frozen with the schema coop3 or coop4 and to no other (IMPL-071, D-147), and
		// the handoff of a turn to one frozen with v3 or coop4 (IMPL-072, D-148).
		optionsFactory, factoryTakesOptions := w.cfg.WorkParticipantTools.(ports.WorkOptionsToolServerFactory)
		decisions := a.workSchemaKind == workbridgev1.SchemaCoop3 || a.workSchemaKind == workbridgev1.SchemaCoop4
		handoff := a.workSchemaKind == workbridgev1.SchemaV3 || a.workSchemaKind == workbridgev1.SchemaCoop4
		roleTools := catalogHasRoleTool(env.Payload.WorkSkillNames)
		needsOptions := factoryTakesOptions && (decisions || handoff || roleTools || a.workLead)
		// A turn that ended without a proof, or with the program, left the skills copied for it in the session of the task.
		removeSkillCopies(roleToolTurnDir(a.workspace))
		var ownerSkills ports.WorkOwnerSkills
		if catalogHasOwnerSkills(env.Payload.WorkSkillNames) {
			reads := w.ownerSkillsFor(env, a.workspace)
			ownerSkills = reads
			defer func() { reads.close(!a.unproven) }()
		}
		switch {
		case needsOptions:
			var roleTool func(context.Context, ports.WorkRoleToolCall) (ports.WorkParticipantResponse, error)
			if roleTools {
				roleTool = roleToolCall
			}
			server, err = optionsFactory.StartWithOptions(runCtx, call, roleTool, ports.WorkToolOptions{
				Files: filesOn, Decisions: decisions, Handoff: handoff, OwnerQuestions: roleTools, ImageGeneration: !a.workTrial && (nativeImages || legacyImages),
				OwnerSkills: ownerSkills, Lead: a.workLead, Engineer: a.workEngineer,
			})
		case roleTools:
			if factory, ok := w.cfg.WorkParticipantTools.(ports.WorkRoleToolServerFactory); ok {
				if filesOn {
					server, err = fileFactory.StartWithFiles(runCtx, call, roleToolCall)
				} else {
					server, err = factory.StartWithRoleTools(runCtx, call, roleToolCall)
				}
			} else {
				err = orch.ErrNotFound
			}
		case filesOn:
			server, err = fileFactory.StartWithFiles(runCtx, call, nil)
		default:
			server, err = w.cfg.WorkParticipantTools.Start(runCtx, call)
		}
		if err != nil {
			if err := a.send(ctx, orch.ReceiptNoSend, failure{Code: "work_skills_unavailable"}); err != nil {
				return
			}
			return
		}
		defer server.Close() //nolint:errcheck // attempt-scoped loopback server
		turn.WorkSkillMCPAddress, turn.WorkSkillMCPToken = server.Address(), server.Token()
		turn.WorkSkillNames = slices.Clone(env.Payload.WorkSkillNames)
		// A Work role with the window image tool may also operate the owner's apps through Computer Use (D-155, D-187 item 7).
		if computerUseAllowed && images && a.workRoleImages {
			turn.ComputerUseCommand = w.cfg.ComputerUseCommand
		}
		if roleTools {
			turn.SystemPrompt += ownerProgressGuidance
		}
		// The Telegram tools of a personal computer are offered with the attempt as their scope, so a repeated write of the attempt meets the
		// same identity (IMPL-084 phase 3-T3). A start that fails leaves the attempt without them; its Work skills still run. The account of the computer
		// is read and written only for the owner's own assignment in the owner's private Work (D-191 item 5, D-187 item 2): the work core confirms
		// it before any Telegram tool, the reads included, is offered, and the writes go through its gate. Without that link no tool is offered.
		// Each read asks the work core again (IMPL-084 phase 7 A13), and the sends are signed with the role of the attempt (A12).
		if binding := workParticipantBinding(env); !a.workTrial && w.cfg.Personal && w.cfg.Telegram != nil && w.cfg.TelegramServers != nil && w.workTelegram != nil {
			if signer, admitted := w.workTelegram.admitsTelegram(runCtx, binding); admitted {
				telegram := w.cfg.Telegram.WithGate(w.workTelegram.gate(binding)).WithAgent(signer).WithReadCheck(w.workTelegram.readCheck(binding))
				if tools := telegram.OfferedTools(); len(tools) > 0 {
					telegramServer, telegramErr := w.cfg.TelegramServers.Start(runCtx, tools, env.AttemptID, telegram)
					if telegramErr != nil {
						w.log.WarnContext(runCtx, "telegram tools unavailable", slog.String("attempt", env.AttemptID), slog.Any("error", telegramErr))
					} else {
						defer telegramServer.Close() //nolint:errcheck // attempt-scoped loopback telegram server
						turn.TelegramMCPAddress, turn.TelegramMCPToken = telegramServer.Address(), telegramServer.Token()
						turn.TelegramTools = slices.Clone(tools)
					}
				}
			}
		}
	}
	cliCtx := runCtx
	if env.Tools == producttools.Catalog {
		defer func() {
			// Per-attempt chosen resources only, and only once the turn's end is proven: a turn
			// whose stop is not proven may still run in them.
			if !a.unproven {
				_ = os.RemoveAll(turn.Workdir)
			}
		}()
		searchPermitted := env.Payload.AllowWebSearch
		if parent := env.Payload.LoopParent; parent != nil {
			searchPermitted = parent.AllowWebSearch
		}
		unrestricted := !protected && !env.Payload.ObserveOnly
		guardApproved := false
		turn.NativeTools = false
		if !wire.APIExecutor(env.Executor) && w.cfg.NativeTools && w.cfg.NativeToolGuard != nil {
			if err := w.cfg.NativeToolGuard.NativeProductToolsReady(runCtx); err == nil {
				guardApproved = true
				turn.NativeTools = unrestricted
			} else {
				w.log.WarnContext(ctx, "native isolation unavailable", slog.Any("error", err))
				// Guard-off still starts a credential-bearing CLI with private
				// proc; an outer same-UID observer makes that dispatch unsafe too.
				if err := a.send(ctx, orch.ReceiptNoSend, failure{Code: "native_isolation_unavailable"}); err != nil {
					return
				}
				return
			}
		}
		// Both CLIs take the permission: Claude through its WebSearch tool, Codex through its hosted web search, which
		// is otherwise off for a catalogue turn (IMPL-083 phase 3 final review F11).
		// This turn will carry a local product catalog. The SDKs cannot
		// combine it with their provider search tools.
		if !wire.APIExecutor(env.Executor) && (unrestricted || guardApproved && searchPermitted) {
			cliCtx = clipolicy.WithWebSearch(runCtx)
		}
		if !turn.NativeTools {
			turn.SystemPrompt += "\nNative filesystem and shell fallback are unavailable for this turn. Breans product reads remain available. Explain unavailable fallback honestly."
			if clipolicy.WebSearchAllowed(cliCtx) {
				turn.SystemPrompt += " Public WebSearch is available."
			}
		}
		state := &toolReads{speech: w.cfg.Speech, turn: runCtx, worker: w, attempt: a, env: env, workdir: turn.Workdir, nativeAllowed: turn.NativeTools, remaining: env.Authority.Bounds.MaxInputBytes - inputBytes(turn) - producttools.ToolFramingBytes, cache: map[string]cachedToolResult{}}
		defer state.voices.stop()
		server, err := w.cfg.ToolServers.Start(runCtx, func(ctx context.Context, call producttools.Call) (producttools.Result, error) {
			if turn.HelperReads != nil {
				reads.Foreign()
			}
			return state.read(ctx, call)
		})
		if err != nil {
			if err := a.send(ctx, orch.ReceiptNoSend, failure{Code: "product_tools_unavailable"}); err != nil {
				return
			}
			return
		}
		defer server.Close() //nolint:errcheck // ephemeral loopback server
		turn.Tools, turn.MCPAddress, turn.MCPToken = producttools.Catalog, server.Address(), server.Token()
		// Capability reporting is diagnostic: send logs persistence failures;
		// actual product reads still require their fail-closed sendTrace receipts.
		_ = a.send(ctx, orch.ReceiptProgress, map[string]any{"type": "tool_capabilities", "catalog": producttools.Catalog, "nativeFilesShell": turn.NativeTools, "nativeUnavailableReason": func() string {
			if turn.NativeTools {
				return ""
			}
			return "protected_native_isolation_unavailable"
		}(), "nativePublicSearch": func() string {
			if wire.APIExecutor(env.Executor) {
				return "unavailable"
			}
			return "provider-configured"
		}()})
	}
	if supported, ok := exec.(interface{ SupportsPublicSearch(ports.Turn) bool }); ok && env.Tools == "none" && env.Payload.AllowWebSearch && !env.Payload.ObserveOnly && env.Payload.LoopParent == nil && supported.SupportsPublicSearch(turn) {
		cliCtx = clipolicy.WithWebSearch(runCtx)
	}
	evidence, factsErr := w.facts(runCtx, env, &turn)
	if factsErr != nil {
		_ = a.send(ctx, orch.ReceiptNoSend, failure{Code: "product_tools_unavailable"})
		return
	}
	if evidence != nil {
		defer evidence.Close() //nolint:errcheck // The listener belongs to this attempt.
		if !wire.APIExecutor(env.Executor) {
			cliCtx = clipolicy.WithWebSearch(runCtx)
		}
	}
	rich, richErr := w.richCheck(runCtx, env, &turn)
	if richErr != nil {
		// The code of a missing product tool: the turn is refused unsent, as one without its catalogue is.
		_ = a.send(ctx, orch.ReceiptNoSend, failure{Code: "product_tools_unavailable"})
		return
	}
	if rich != nil {
		defer rich.Close() //nolint:errcheck // attempt-owned listener
	}
	help, helpErr := w.computerHelp(runCtx, a, &turn)
	if helpErr != nil {
		_ = a.send(ctx, orch.ReceiptNoSend, failure{Code: "computer_help_unavailable"})
		return
	}
	if help != nil {
		defer help.Close() //nolint:errcheck // attempt-owned listener
	}
	stopBeat := make(chan struct{})
	beatDone := make(chan struct{})
	go func() {
		defer close(beatDone)
		if a.local != nil {
			// The local lane renews no fence: its attempt ends with its context, which the terminal reads (IMPL-083 phase 4 block R).
			<-stopBeat
			return
		}
		w.heartbeat(runCtx, env, cancel, stopBeat)
	}()
	searched := false
	events := make(chan ports.TurnEvent, 16)
	forwarded := make(chan struct{})
	go func() {
		defer close(forwarded)
		count := 0
		for ev := range events {
			if ev.Type == "web_search" {
				searched = true
				ev.Body = nil
			}
			if evidence != nil {
				continue
			}
			if count < 256 {
				if env.Payload.LoopParent != nil && len(ev.Body) != 0 {
					ev.Body, _, _ = orch.SanitizeImageJSON(ev.Body)
				}
				// send logs diagnostic persistence failures. Keep draining even
				// on failure so progress loss cannot block or cancel the CLI.
				_ = a.send(ctx, orch.ReceiptProgress, ev)
				count++
			}
		}
	}()
	if marker, ok := w.cfg.Journal.(ports.TurnProofJournal); ok && a.local == nil {
		// The launcher runs the model under a unit id derived from the attempt, and the journal
		// records that it may exist as soon as the command is built, before the process is spawned
		// (IMPL-059 B7). Version probes, quota probes and instrumental tasks never get here.
		turn.LauncherTurn = orch.LauncherTurn(env.AttemptID, env.Fence)
		turn.Assembled = func() error { return marker.MarkTurn(ctx, env.AttemptID, env.Fence, env.PrincipalID) }
	}
	// A provider CLI refreshes its login in the login folder itself: nothing is sealed after the run.
	a.workParticipantMayHaveStarted = true
	stage := w.observeWorkTurn(runCtx, a, &turn)
	endLive := a.login.begin()
	stopClock := a.job.clock()
	result, err := w.runTurn(cliCtx, a, exec, turn, events)
	stopClock()
	imageUsage.merge(&result)
	endLive()
	a.login.report(env.AttemptID, err)
	finishedAt := w.cfg.Now()
	holdLost := false
	if errors.Is(err, ports.ErrCredentialRecovery) {
		a.unproven = true
		w.keepAttempt(env.AttemptID)
		// On disk too, before any receipt: a restart loses the record above, and the final receipt
		// of this attempt keeps it out of the journal's list of turns awaiting proof. When the
		// marker cannot be written, no final receipt is journaled at all (below): the attempt stays
		// unsealed, so that the next start closes it as interrupted with its proof pending and the
		// journal itself keeps the obligation.
		holdLost = w.markUnproven(ctx, env, turn) != nil
		// The CLI may still run in the principal's folder: the folder is held until the
		// launcher proves its stop, and no later turn, session, activation or probe uses it.
		// It is recorded at once, before the progress forwarder and the heartbeat are waited for: a
		// slow Orchestrator must not delay a hold for a stop already known to be unproven (H5), and
		// however the turn is classified below (cancelled, stale fence, error):
		// the unproven stop is a fact about the folder, not about the receipt (G2).
		if holder, ok := w.cfg.Credentials.(RecoveryHolder); ok {
			holder.Unproven(ctx, env.PrincipalID, err)
		}
	}
	stage.done(finishedAt)
	close(events)
	<-forwarded
	result.WebChecked = result.WebChecked || searched
	if evidence != nil {
		report := evidence.Report()
		result.WebChecked = result.WebChecked || len(report.Sources) > 0
		report.Web = factsWeb(env.Executor)
		_, observable := exec.(interface{ ReportsWebSearch() })
		report.Foreign = report.Foreign || len(report.Sources) > 0 || searched || (!observable && report.Web == producttools.WebSearchAndPages)
		result.Facts = &report
	}
	close(stopBeat)
	<-beatDone
	cause := context.Cause(runCtx)
	if err != nil && evidence != nil {
		w.log.WarnContext(ctx, "author turn failed", slog.String("attempt", env.AttemptID), slog.String("executor", env.Executor))
	} else if err != nil {
		// The receipt carries only the safe class; the operator log keeps
		// the CLI's own report and the end of its stderr (a launcher refusal).
		attrs := []any{slog.String("attempt", env.AttemptID), slog.String("executor", env.Executor), slog.String("class", safeMessage(err)), slog.String("error", orch.RedactImageData(err.Error()))}
		var exit interface{ StderrTail() string }
		if errors.As(err, &exit) && exit.StderrTail() != "" {
			attrs = append(attrs, slog.String("stderr", orch.RedactImageData(exit.StderrTail())))
		}
		w.log.WarnContext(ctx, "turn failed", attrs...)
	}
	if holdLost {
		// No receipt that could seal the attempt (cancelled, error, result): see above.
		return
	}
	cancelled := errors.Is(cause, errCancelRequested) || a.canceledLocally(ctx)
	staleFence := !cancelled && errors.Is(cause, orch.ErrStaleFence)
	// Provider request IDs are external. Only the host can bind SDK usage to this attempt.
	if wire.APIExecutor(env.Executor) && result.Usage != nil {
		result.Usage.SeriesID = env.AttemptID
		if err != nil && !errors.Is(err, ports.ErrNotStarted) && !staleFence {
			result.Usage.Complete = false
			if sendErr := a.send(ctx, orch.ReceiptUsage, result.Usage); sendErr != nil {
				return
			}
		}
	}
	switched := !cancelled && !staleFence && !errors.Is(err, ports.ErrCredentialRecovery) && a.local == nil && a.login.switchable(err, a.task != nil)
	closedCode := ""
	if !switched && !cancelled && !staleFence && !errors.Is(err, ports.ErrCredentialRecovery) && a.login.closes(err) {
		closedCode = a.login.closedCode()
	}
	if !switched && !staleFence {
		// The turn ends here: its circle of logins ends with it, before the receipt lets a next turn of the job start.
		a.login.endCircle()
	}
	switch {
	case cancelled:
		if err := a.send(ctx, orch.ReceiptCancelled, failure{Code: "cancelled"}); err != nil {
			return
		}
	case staleFence:
		// Another fence owns the job: report nothing that could publish.
	case errors.Is(err, ports.ErrCredentialRecovery):
		if err := a.send(ctx, orch.ReceiptError, failure{Code: "credential_cleanup_unknown"}); err != nil {
			return
		}
	case switched:
		// The provider refused the login before the turn did anything, and another login can run it now: a no_send, so the Orchestrator
		// offers the turn again at once under a new attempt and a new launcher unit, and the next login of the owner's order takes it.
		if err := a.send(ctx, orch.ReceiptNoSend, failure{Code: codeLoginSwitched}); err != nil {
			return
		}
	case closedCode != "":
		// The circle of logins came back to its start without a login that runs the turn: every login at its limit gives the limit code
		// with the real earliest reset, otherwise the cause and the action the logins wait for, not a bare failure (IMPL-087 F05).
		if err := a.send(ctx, orch.ReceiptError, failure{Code: a.limitCode(closedCode, err), Message: safeMessage(err)}); err != nil {
			return
		}
	case providerLimit(err) != nil:
		// The CLI reached the provider and was refused at the limit of the login (OQ-34): an error after the send with
		// the code of the limit, never a no_send, which the queue would retry at once into the same limit. The code is a
		// word of the platform with the reset time, so the work core holds the work instead of spending an attempt. With
		// provider logins the reset is the time the logins of this computer are next available (IMPL-084 D-192 §5).
		code := providerLimit(err).Code()
		if a.login != nil {
			code = (&ports.ProviderLimitError{ResetAt: a.login.resetAt(), Err: err}).Code()
		}
		if err := a.send(ctx, orch.ReceiptError, failure{Code: a.limitCode(code, err), Message: safeMessage(err)}); err != nil {
			return
		}
	case errors.Is(err, ports.ErrNotStarted):
		if err := a.send(ctx, orch.ReceiptNoSend, failure{Code: notStartedCode(err)}); err != nil {
			return
		}
	case err != nil && errors.Is(err, context.DeadlineExceeded) && ctx.Err() == nil:
		if err := a.send(ctx, orch.ReceiptError, failure{Code: "timeout", Message: "turn exceeded its timeout"}); err != nil {
			return
		}
	case err != nil:
		if err := a.send(ctx, orch.ReceiptError, failure{Code: failureCode(err), Message: safeMessage(err)}); err != nil {
			return
		}
	default:
		// Check before file uploads, native capture, discussion candidates and job checkpoints.
		if w.protectedOutput(result) {
			if result.Usage != nil {
				if err := a.send(ctx, orch.ReceiptUsage, result.Usage); err != nil {
					return
				}
			}
			_ = a.send(ctx, orch.ReceiptError, failure{Code: "executor_error", Message: "protected output"})
			return
		}
		if turn.AdmitsToolImages() || env.Payload.LoopParent != nil {
			// The answer of a turn that could see an image goes to Core without image data, in the result and in the journal of its receipt (D-156 point 6).
			result = withoutImageData(result)
		}
		if env.Payload.LoopParent != nil {
			// Only this computer names the files of a helper; those it left for the owner go with its result (IMPL-085).
			folder := ""
			if a.helperFolder != nil {
				folder = a.helperFolder.Folder
			}
			filesCtx, send, endFiles := ctx, helperSend(nil), func() {}
			if folder != "" {
				// All the work with the files shares one budget of the time of the turn, under a lease renewed from its start; a file
				// past the inline bound is streamed to Core before the result.
				deadline, _ := runCtx.Deadline()
				if a.job != nil {
					// The time of a leg belongs to its CLI: what it left is collected in full, and sent apart from it (finishJob).
					deadline = time.Now().Add(2 * helperFilesAtMost)
				}
				filesCtx, send, endFiles = w.helperFileWork(ctx, env, deadline, a.local == nil)
				if a.job != nil && send != nil {
					send = func(int, string, *os.File, int64, string) error { return nil }
				}
			}
			keep := false
			result, keep = w.withHelperFiles(filesCtx, env.AttemptID, folder, result, send)
			endFiles()
			if keep && a.job == nil {
				a.keepHelperFolder = true
				w.markHelperFolder(folder)
			}
		}
		if a.pub != nil {
			// A shared-loop Discussion attempt keeps no native state: its candidate is accepted before its result receipt (IMPL-083 phase 5 H).
			w.finishDiscussion(ctx, a, result, continuation)
			return
		}
		if result.Usage != nil {
			// Credentials and streams are already closed. A missing durable
			// usage receipt must withhold native capture and final publication.
			if err := a.send(ctx, orch.ReceiptUsage, result.Usage); err != nil {
				return
			}
		}
		if a.task != nil {
			// The passport names the native session of this turn only now that its result goes out (IMPL-072 A4 step 5).
			caps, _ := w.capsOf(env.Executor)
			w.sealTaskOn(ctx, a.task, env, a.login.capsOf(caps), turn, result.NativeHandle, a.login)
		}
		ref := w.captureNative(ctx, env, exec, turn, result)
		// A provider handle never leaves the host: only the sealed tentative
		// reference does, and only the session's current holder accepts it.
		result.NativeHandle = ""
		result.Continuation = string(continuation.Outcome)
		receipt := resultReceipt{TurnResult: result, ContinuationReason: continuation.Reason, NativeState: ref}
		if turn.HelperReads != nil {
			receipt.ReadForeign = reads.report()
		}
		if a.job != nil {
			w.finishJob(ctx, a, receipt)
			return
		}
		if err := a.send(ctx, orch.ReceiptResult, receipt); err != nil {
			return
		}
	}
}

func (w *Worker) protectedOutput(v any) bool {
	if w.Protected == nil || !w.Protected.Active() {
		return false
	}
	raw, err := json.Marshal(v)
	return err != nil || w.Protected.Contains(raw)
}

var errCancelRequested = errors.New("cancel requested by orchestrator")

func (w *Worker) heartbeat(ctx context.Context, env ports.Envelope, cancel context.CancelCauseFunc, stop <-chan struct{}) {
	w.mu.Lock()
	every := max(w.lease/3, 200*time.Millisecond)
	w.mu.Unlock()
	if env.LeaseTTL > 0 {
		every = max(env.LeaseTTL/3, 200*time.Millisecond)
	}
	t := time.NewTicker(every)
	defer t.Stop()
	lost := false
	for {
		select {
		case <-stop:
			return
		case <-ctx.Done():
			return
		case <-t.C:
		}
		stopNow, err := w.link.Heartbeat(ctx, env.AttemptID, env.Fence)
		switch {
		case errors.Is(err, orch.ErrLeaseLost) && (jobOf(env) != nil || env.Payload.WorkAttempt != nil):
			// heartbeat keeps asking so the server can restore the lease and deliver a pending stop.
			if !lost {
				w.log.WarnContext(ctx, "attempt lease lost, continuing heartbeats", slog.String("attempt", env.AttemptID))
			}
			lost = true
		case errors.Is(err, orch.ErrLeaseLost):
			// Still the job's newest attempt: finish and report, so the
			// result or usage resolves the unknown outcome.
			w.log.WarnContext(ctx, "lease lost, finishing turn", slog.String("attempt", env.AttemptID))
			return
		case errors.Is(err, orch.ErrStaleFence):
			cancel(orch.ErrStaleFence)
			return
		case err != nil:
			w.log.WarnContext(ctx, "heartbeat failed", slog.String("attempt", env.AttemptID), slog.Any("error", err))
		case stopNow:
			cancel(errCancelRequested)
			return
		default:
			lost = false
		}
	}
}

func (w *Worker) turn(env ports.Envelope) (ports.Turn, error) {
	root := w.sessionRoot(env)
	work, home := filepath.Join(root, "work"), filepath.Join(root, "home")
	for _, dir := range []string{work, home} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return ports.Turn{}, err
		}
	}
	turn := ports.Turn{
		Mode: ports.TurnStart, SystemPrompt: env.Payload.SystemPrompt, UserPrompt: env.Payload.UserPrompt,
		ImagePrompt: env.Payload.ImagePrompt,
		Ephemeral:   env.Payload.NoSessionPersistence || env.Payload.LoopParent != nil,
		// A job queued before D-74 may still name a level above high; the
		// host never passes it to a provider CLI.
		OutputSchema: env.Payload.OutputSchema, Model: env.Model, Effort: effectiveEffort(env), Workdir: work, Home: home,
		Env: append(append([]string{}, w.cfg.Env...), "HOME="+home), Attachments: env.Payload.Attachments,
		MaxOutputBytes: env.Limits.MaxOutputBytes, MaxRSSMB: env.Limits.MaxRSSMB,
		// The personal deny profile (D-92 item 8): the adapter applies it to every profile-required turn.
		ProfileRequired: orch.ProfileRequired(env.Authority, env.Executor, env.Tools),
		CrossPerson:     orch.CrossPersonRun(env.Authority, env.SelectedRoute),
		ToolDenyPaths:   w.denyPaths(),
	}
	if wire.APIExecutor(env.Executor) {
		turn.Principal = env.PrincipalID
	}
	if env.Limits.TimeoutMS > 0 {
		turn.Timeout = time.Duration(env.Limits.TimeoutMS) * time.Millisecond
	}
	return turn, nil
}

// denyPaths returns the paths that every provider turn of this host denies to its tools: the data directory of
// the local Work core when this machine runs one (IMPL-067 B3). The adapters decide how a deny applies; the
// claude adapter does not read ToolDenyPaths yet, which is open for the B4 role contract.
func (w *Worker) denyPaths() []string {
	if w.cfg.WorkCoreDir == "" {
		return nil
	}
	return []string{w.cfg.WorkCoreDir}
}

// providerLimit returns the limit of the login the adapter of the CLI recognized in err, or nil when err is no such limit.
func providerLimit(err error) *ports.ProviderLimitError {
	if limit, ok := errors.AsType[*ports.ProviderLimitError](err); ok {
		return limit
	}
	return nil
}

// limitCode adds to the limit code of a Work turn the proof that the provider refused it before it did anything: the work then goes on by
// itself after the reset, while a turn that may have changed something waits for the owner (IMPL-129). A turn of the local lane ends with
// a contract of its own, which carries no such proof.
func (a *attempt) limitCode(code string, err error) string {
	work := a.env.Authority != nil && a.env.Authority.Origin == orch.OriginCoreWork.Scope()
	if _, limited := workbridgev1.ParseProviderLimit(code); !work || !limited || a.local != nil || !errors.Is(err, ports.ErrRefusedBeforeWork) {
		return code
	}
	return workbridgev1.IdleProviderLimit(code)
}

// safeMessage keeps provider output out of receipts: only the error class.
func safeMessage(err error) string {
	var e interface{ Safe() string }
	if errors.As(err, &e) {
		return e.Safe()
	}
	if errors.Is(err, context.Canceled) {
		// A run ended by the host itself (a worker restart) returns only this cause.
		return "interrupted"
	}
	if inner := errors.Unwrap(err); inner != nil {
		return fmt.Sprintf("%T", inner)
	}
	return fmt.Sprintf("%T", err)
}

func sleep(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

// inputBytes conservatively counts the supplied text/schema and attachments
// after fetch; provider token estimates remain a separate, explicit figure.
func inputBytes(turn ports.Turn) int64 {
	size := int64(len(turn.SystemPrompt) + len(turn.UserPrompt) + len(turn.OutputSchema))
	for _, p := range turn.Prepared {
		part := preparedInputBytes(p)
		if part > math.MaxInt64-size {
			return math.MaxInt64
		}
		size += part
	}
	return size
}

func preparedInputBytes(p ports.PreparedAttachment) int64 {
	size := int64(len(p.Note) + len(p.Name) + len(p.DocumentText))
	if p.ImagePath != "" {
		info, err := os.Stat(p.ImagePath)
		if err != nil {
			return math.MaxInt64
		}
		// Streaming image JSON base64 uses at most 4 bytes per 3 raw bytes.
		size += ((info.Size() + 2) / 3) * 4
	}
	return size
}
