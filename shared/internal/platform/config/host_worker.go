package config

import (
	"errors"
	"fmt"
	"net"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/caarlos0/env/v11"
)

// HostWorkerConfig is the whole configuration of cmd/hostworker.
type HostWorkerConfig struct {
	AttachmentMediaConfig
	// PersonalKeyRoot selects an enrolled private machine identity; no shared machine keys are accepted.
	PersonalKeyRoot string `env:"HOST_PERSONAL_KEY_ROOT"`
	// PersonalExecutor is HOST_PERSONAL_EXECUTOR: the explicitly selected provider runtime of the owner scope, or a
	// comma-separated set of them ("codex,claude") for a computer enrolled for mixed providers (IMPL-067 B7b); the first is
	// the scope's first executor. Read it through PersonalExecutors.
	PersonalExecutor string `env:"HOST_PERSONAL_EXECUTOR"`
	// PersonalMaxActive is a positive local cap; server admission may impose a lower scope/group limit.
	PersonalMaxActive int `env:"HOST_PERSONAL_MAX_ACTIVE" envDefault:"1"`
	// WorkLeasePublicKey is HOST_WORK_LEASE_PUBLIC_KEY: base64 of Core's Ed25519 lease key (IMPL-083 phase 4 §4.1). Without it the
	// computer verifies no local lease and announces no local Work lane; the old Bridge path stays.
	WorkLeasePublicKey string `env:"HOST_WORK_LEASE_PUBLIC_KEY"`
	// SharedKeyRoot is HOST_SHARED_KEY_ROOT: the private directory of the sealed machine key that
	// an administrator-created shared worker enrolled with (hostpair -mode shared). It selects the
	// "shared connected worker" mode: a worker on another machine that signs with that key over the
	// public Orchestrator URL, never with HOST_ORCH_KEY (IMPL-059 B6a).
	SharedKeyRoot string `env:"HOST_SHARED_KEY_ROOT"`
	// SharedProviders is HOST_SHARED_PROVIDERS: the providers this connected worker
	// installs and runs; empty means both. The Orchestrator still admits only the providers the
	// administrator allowed for the worker.
	SharedProviders []string `env:"HOST_SHARED_PROVIDERS" envSeparator:","`
	// VaultKey is HOST_PROVIDER_VAULT_KEY: a separate base64 AES-256 key, needed only to
	// migrate a login the retired encrypted vault still holds (D-92 item 9).
	VaultKey string `env:"HOST_PROVIDER_VAULT_KEY"`
	// VaultKeyID identifies the current independently managed vault key.
	VaultKeyID string `env:"HOST_PROVIDER_VAULT_KEY_ID"`
	// VaultPreviousKeys is a JSON object of previous key IDs to base64 keys.
	VaultPreviousKeys string `env:"HOST_PROVIDER_VAULT_PREVIOUS_KEYS"`
	// CredentialRuntime is a dedicated private tmpfs directory, provisioned separately.
	CredentialRuntime string `env:"HOST_PROVIDER_CREDENTIAL_RUNTIME"`
	// Concurrency is the maximum number of concurrent CLI jobs on this host.
	Concurrency int `env:"HOST_CONCURRENCY" envDefault:"2"`
	// WorkCoop is HOST_WORK_COOP_ENABLED: whether this host is ready to announce work_coop_v1, the cooperation protocol of a work
	// (IMPL-067 10F, K117). On an owner's computer `breans work on` gives the same readiness (the -workcoop argument of
	// the worker, R-008), so this key is for a stand. It is off by default, and the host announces nothing of it until it is
	// set, and then only while its work core is verified and live; Core announces its own side with WORK_COOP_ENABLED, which
	// outranks it, so a work cooperates only when both are on.
	WorkCoop bool `env:"HOST_WORK_COOP_ENABLED" envDefault:"false"`
	// WorkExperimentBaseline is HOST_WORK_EXPERIMENT_BASELINE: an EXPERIMENTAL switch for the comparison P9 of IMPL-072 (D-148) and for nothing
	// else. Empty (the default) changes nothing. "no-task-session" keeps the work handoff but does not announce work_task_session_v1 (variant B1:
	// every turn of a task starts from the whole input). "no-handoff" announces neither work_handoff_v1 nor work_task_session_v1, so Core freezes
	// the cooperator prompt version a computer without them earns (before version 8) for the NEW works (variant B0). Any other value fails the start
	// of the host (fail closed). Read it through the constants WorkBaselineNoTaskSession and WorkBaselineNoHandoff.
	WorkExperimentBaseline string `env:"HOST_WORK_EXPERIMENT_BASELINE"`
	// WorkFilesDir is HOST_WORK_FILES_DIR: the directory of the store of the files of a Work on this computer (IMPL-071 P7). Empty
	// is the directory "workfiles" of the state root. It must lie outside every work folder and session.
	WorkFilesDir string `env:"HOST_WORK_FILES_DIR"`
	// WorkFilesMaxBytes is HOST_WORK_FILES_MAX_BYTES, the local bound of all the files the store holds; default 2 GiB.
	WorkFilesMaxBytes int64 `env:"HOST_WORK_FILES_MAX_BYTES" envDefault:"2147483648"`
	// WorkFilesMaxWorkBytes is HOST_WORK_FILES_MAX_WORK_BYTES, the local bound of the files one work holds; default 500 MiB.
	WorkFilesMaxWorkBytes int64 `env:"HOST_WORK_FILES_MAX_WORK_BYTES" envDefault:"524288000"`
	// WorkFilesSweepInterval is HOST_WORK_FILES_SWEEP_INTERVAL, how often the store removes its left-over temporary files and
	// the files that outlived their purpose; default 15m.
	WorkFilesSweepInterval time.Duration `env:"HOST_WORK_FILES_SWEEP_INTERVAL" envDefault:"15m"`
	// WorkFilesDeliveryWait is HOST_WORK_FILES_DELIVERY_WAIT, the longest a turn of a Work waits at its start for the files of its messages
	// that this computer has not received yet (IMPL-071 P7): the turn asks the inbox to receive them at once and waits for the outcome of each
	// no longer than this; a file that did not arrive is named as not delivered yet and the turn goes on with its text. Zero waits for nothing;
	// default 20s.
	WorkFilesDeliveryWait time.Duration `env:"HOST_WORK_FILES_DELIVERY_WAIT" envDefault:"20s"`
	// HostID is HOST_ID, required; lower-case id matching HOST_ORCH_KEY_<id>.
	HostID string `env:"HOST_ID,required,notEmpty"`
	// Release is APP_RELEASE, the release the worker reports when it registers: the release label
	// of the Orchestrator's bundle on a shared worker, the PM2 label on the server. LoadHostWorker sets
	// "dev" when it is empty (a personal machine without a release).
	Release string `env:"APP_RELEASE"`
	// OrchURL is HOST_ORCH_URL, required; the Orchestrator base URL with trailing slashes trimmed. It is the private
	// URL for the main worker on the server and the public https URL for a personal or shared connected worker.
	OrchURL string `env:"HOST_ORCH_URL,required,notEmpty"`
	// OrchKey is HOST_ORCH_KEY, required only for shared hosts; signs calls to Orchestrator.
	OrchKey string `env:"HOST_ORCH_KEY"`
	// HealthAddr is HOST_HEALTH_ADDR; default 127.0.0.1:18617 and must be
	// loopback: the host has no public listener.
	HealthAddr string `env:"HOST_HEALTH_ADDR" envDefault:"127.0.0.1:18617"`
	// StateRoot is HOST_STATE_ROOT; default .artifacts/hostworker.
	StateRoot string `env:"HOST_STATE_ROOT" envDefault:".artifacts/hostworker"`
	// SpeechDir is HOST_SPEECH_DIR: where a server installs the speech recogniser (about 1 GB) for the dictation of people without a
	// computer of their own (D-225). Empty means that this server does not recognise speech. The installed program of a person's computer
	// keeps the recogniser in its own directory and does not need it.
	SpeechDir string `env:"HOST_SPEECH_DIR"`
	// TelegramAPIID is OPS_TELEGRAM_APP_API_ID: the application id of Breans at Telegram. Zero leaves Telegram unconfigured on this computer;
	// a release build supplies it through [LoadHostWorkerWithBuildKey]. It is set together with TelegramAPIHash, never alone.
	TelegramAPIID int `env:"OPS_TELEGRAM_APP_API_ID"`
	// TelegramAPIHash is OPS_TELEGRAM_APP_API_HASH: the application hash of Breans at Telegram, 32 hexadecimal characters. It is a build
	// secret: no log, error or message carries its value.
	TelegramAPIHash string `env:"OPS_TELEGRAM_APP_API_HASH"`
	// GeminiAPIKey and DeepSeekAPIKey belong to the system host only. They
	// are never inherited by personal workers, CLI login processes or tools.
	GeminiAPIKey   string `env:"HOST_GEMINI_API_KEY" json:"-"`
	DeepSeekAPIKey string `env:"HOST_DEEPSEEK_API_KEY" json:"-"`
	// CodexBin is HOST_CODEX_BIN; default codex.
	CodexBin string `env:"HOST_CODEX_BIN" envDefault:"codex"`
	// CodexModelCatalogFile is HOST_CODEX_MODEL_CATALOG_FILE; empty selects the
	// bundled catalog only for fresh product-read bundled-catalog model batch turns; other
	// turns and main sessions keep native discovery. When set, it wins and names
	// an owned 0600 complete catalog; missing models are refused without fallback.
	CodexModelCatalogFile string `env:"HOST_CODEX_MODEL_CATALOG_FILE"`
	// ClaudeBin is HOST_CLAUDE_BIN; default claude.
	ClaudeBin string `env:"HOST_CLAUDE_BIN" envDefault:"claude"`
	// Fake is HOST_FAKE; default true. Uses the fake CLI adapter; no provider
	// is called (D-72: live providers only after deploy gates).
	Fake bool `env:"HOST_FAKE" envDefault:"true"`
	// FakeContinue is HOST_FAKE_CONTINUE: addressed (default), always or
	// never — how the fake answers in mutual rounds.
	FakeContinue string `env:"HOST_FAKE_CONTINUE" envDefault:"addressed"`
	// AttachmentFetchKey is HOST_ATTACHMENT_FETCH_KEY: Core's
	// ATTACHMENT_FETCH_KEY, sent when fetching attachment content. Empty
	// leaves attachments unreadable (the turn still runs).
	AttachmentFetchKey string `env:"HOST_ATTACHMENT_FETCH_KEY"`
	// FakeDelayMS is HOST_FAKE_DELAY_MS; default 50. Fake answer delay.
	FakeDelayMS int `env:"HOST_FAKE_DELAY_MS" envDefault:"50"`
	// AgentUser is HOST_AGENT_USER; empty (default) runs provider CLIs as
	// the host worker's own user. On Linux a user name runs every CLI as
	// that unprivileged user through AgentSudo and AgentLauncher
	// (the provisioning of the server); only then is the Codex route
	// isolated. Other platforms refuse a non-empty value.
	AgentUser string `env:"HOST_AGENT_USER"`
	// AgentLauncher is HOST_AGENT_LAUNCHER; default
	// /usr/local/lib/threads-agent/launch, the root-owned script that the
	// sudo rule allows to run as AgentUser.
	AgentLauncher string `env:"HOST_AGENT_LAUNCHER" envDefault:"/usr/local/lib/threads-agent/launch"`
	// AgentSudo is HOST_AGENT_SUDO; default /usr/bin/sudo.
	AgentSudo string `env:"HOST_AGENT_SUDO" envDefault:"/usr/bin/sudo"`
	// PrincipalsRoot is HOST_PRINCIPALS_ROOT: the directory of one login folder per
	// principal (D-92 item 9). Turns and work sessions run their CLI in the folder of
	// their principal; empty selects <HOST_STATE_ROOT>/principals.
	PrincipalsRoot string `env:"HOST_PRINCIPALS_ROOT"`
	// LogLevel is LOG_LEVEL; default info.
	LogLevel string `env:"LOG_LEVEL" envDefault:"info"`
	// ShutdownTimeout is SHUTDOWN_TIMEOUT; default 10s.
	ShutdownTimeout time.Duration `env:"SHUTDOWN_TIMEOUT" envDefault:"10s"`
	// MachineHTTPTimeout is MACHINE_HTTP_TIMEOUT; default 35s, above the
	// Orchestrator long-poll.
	MachineHTTPTimeout time.Duration `env:"MACHINE_HTTP_TIMEOUT" envDefault:"35s"`
}

// The values of HOST_WORK_EXPERIMENT_BASELINE (experimental, IMPL-072 P9 only); the empty value is the default and changes nothing.
const (
	// WorkBaselineNoTaskSession is variant B1: the host does not announce work_task_session_v1, the handoff stays.
	WorkBaselineNoTaskSession = "no-task-session"
	// WorkBaselineNoHandoff is variant B0: the host announces neither work_handoff_v1 nor work_task_session_v1.
	WorkBaselineNoHandoff = "no-handoff"
)

// LoadHostWorker reads and validates [HostWorkerConfig].
func LoadHostWorker() (HostWorkerConfig, error) {
	var cfg HostWorkerConfig
	if err := env.Parse(&cfg); err != nil {
		return HostWorkerConfig{}, fmt.Errorf("parse environment: %w", err)
	}
	if cfg.PersonalKeyRoot != "" {
		cfg.GeminiAPIKey, cfg.DeepSeekAPIKey = "", ""
	}
	switch cfg.WorkExperimentBaseline {
	case "", WorkBaselineNoTaskSession, WorkBaselineNoHandoff:
	default:
		return HostWorkerConfig{}, fmt.Errorf("HOST_WORK_EXPERIMENT_BASELINE %q must be empty, %q or %q", cfg.WorkExperimentBaseline, WorkBaselineNoTaskSession, WorkBaselineNoHandoff)
	}
	if cfg.Concurrency <= 0 {
		return HostWorkerConfig{}, errors.New("HOST_CONCURRENCY must be positive")
	}
	if err := cfg.ValidateTelegram(); err != nil {
		return HostWorkerConfig{}, err
	}
	if cfg.WorkFilesDeliveryWait < 0 {
		return HostWorkerConfig{}, errors.New("HOST_WORK_FILES_DELIVERY_WAIT must not be negative")
	}
	if cfg.WorkFilesMaxBytes <= 0 || cfg.WorkFilesMaxWorkBytes <= 0 || cfg.WorkFilesSweepInterval <= 0 {
		return HostWorkerConfig{}, errors.New("HOST_WORK_FILES_MAX_BYTES, HOST_WORK_FILES_MAX_WORK_BYTES and HOST_WORK_FILES_SWEEP_INTERVAL must be positive")
	}
	cfg.HostID = strings.ToLower(cfg.HostID)
	if !validRelease(cfg.Release) {
		return HostWorkerConfig{}, errors.New("APP_RELEASE must be at most 64 letters, digits, '.', '_' or '-'")
	}
	if cfg.Release == "" {
		cfg.Release = "dev"
	}
	cfg.OrchURL = normalizedOrchURL(cfg.OrchURL)
	if err := cfg.ValidatePersonal(); err != nil {
		return HostWorkerConfig{}, err
	}
	if err := cfg.ValidateShared(); err != nil {
		return HostWorkerConfig{}, err
	}
	if cfg.SharedConnected() {
		// The machine client appends absolute paths to the base, and the signature covers the
		// path: a trailing slash would send "//internal/v1/..." and the mux redirect would
		// change the signed path, so the loaded config keeps the normalised base.
		base, err := publicBaseURL("HOST_ORCH_URL", cfg.OrchURL)
		if err != nil {
			return HostWorkerConfig{}, err
		}
		cfg.OrchURL = base
	}
	if cfg.PersonalKeyRoot == "" && cfg.SharedKeyRoot == "" {
		if cfg.OrchKey == "" {
			return HostWorkerConfig{}, errors.New("HOST_ORCH_KEY is required for shared hosts")
		}
		if err := keys(map[string]string{"HOST_ORCH_KEY": cfg.OrchKey}); err != nil {
			return HostWorkerConfig{}, err
		}
	} else if cfg.PersonalKeyRoot != "" && cfg.Concurrency > cfg.PersonalMaxActive {
		cfg.Concurrency = cfg.PersonalMaxActive
	}
	if err := absoluteURL("HOST_ORCH_URL", cfg.OrchURL, false); err != nil {
		return HostWorkerConfig{}, err
	}
	host, _, err := net.SplitHostPort(cfg.HealthAddr)
	if err != nil || !isLoopbackHost(host) {
		return HostWorkerConfig{}, fmt.Errorf("HOST_HEALTH_ADDR %q must be a loopback host:port", cfg.HealthAddr)
	}
	if cfg.ShutdownTimeout <= 0 || cfg.MachineHTTPTimeout <= 0 || cfg.FakeDelayMS < 0 {
		return HostWorkerConfig{}, errors.New("host worker timeouts must be positive and HOST_FAKE_DELAY_MS not negative")
	}
	if cfg.FakeContinue != "addressed" && cfg.FakeContinue != "always" && cfg.FakeContinue != "never" {
		return HostWorkerConfig{}, fmt.Errorf("HOST_FAKE_CONTINUE %q must be addressed, always or never", cfg.FakeContinue)
	}
	if cfg.AgentUser != "" {
		if !agentUser.MatchString(cfg.AgentUser) {
			return HostWorkerConfig{}, fmt.Errorf("HOST_AGENT_USER %q must be a lower-case Unix user name", cfg.AgentUser)
		}
		if !filepath.IsAbs(cfg.AgentLauncher) || !filepath.IsAbs(cfg.AgentSudo) || (cfg.PrincipalsRoot != "" && !filepath.IsAbs(cfg.PrincipalsRoot)) {
			return HostWorkerConfig{}, errors.New("HOST_AGENT_LAUNCHER, HOST_AGENT_SUDO and HOST_PRINCIPALS_ROOT must be absolute paths")
		}
	}
	if err := cfg.ValidateVault(); err != nil {
		return HostWorkerConfig{}, err
	}
	return cfg, nil
}

var agentUser = regexp.MustCompile(`^[a-z_][a-z0-9_-]{0,31}$`)

// normalizedOrchURL strips the trailing slashes of HOST_ORCH_URL in every mode (D2). The machine client
// appends absolute paths to the base and signs the path, so a trailing slash would sign "//internal/v1/...".
func normalizedOrchURL(raw string) string { return strings.TrimRight(raw, "/") }
