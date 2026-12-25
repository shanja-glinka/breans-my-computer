package config

import (
	"errors"
	"fmt"
	"time"

	"github.com/caarlos0/env/v11"
)

// HostWorkSessionsConfig enables administrative work sessions on a host
// (IMPL-050 B-TERM-BE). It is read separately from [HostWorkerConfig].
type HostWorkSessionsConfig struct {
	// Enabled is HOST_WORK_SESSIONS; default true. Without tmux the host
	// logs a warning and announces no sessions.
	Enabled bool `env:"HOST_WORK_SESSIONS" envDefault:"true"`
	// TmuxBin is HOST_TMUX_BIN; default tmux from PATH.
	TmuxBin string `env:"HOST_TMUX_BIN" envDefault:"tmux"`
	// Root is HOST_WORK_SESSION_ROOT, the only directory sessions work in;
	// default <HOST_STATE_ROOT>/workspaces.
	Root string `env:"HOST_WORK_SESSION_ROOT"`
	// Real is HOST_WORK_SESSIONS_REAL; default false. Real Codex/Claude
	// interactive sessions start only after the T0 probe of this host
	// (concept 09 §9); without it they are refused, never substituted.
	Real bool `env:"HOST_WORK_SESSIONS_REAL" envDefault:"false"`
	// InputTimeout is HOST_WORK_SESSION_INPUT_TIMEOUT; default 30m. The
	// start task waits this long for the CLI's prompt, then is dropped.
	InputTimeout time.Duration `env:"HOST_WORK_SESSION_INPUT_TIMEOUT" envDefault:"30m"`
	// QuestionGrace is HOST_WORK_SESSION_QUESTION_GRACE; default 20s. A
	// screen without a prompt this long asks the user to answer it.
	QuestionGrace time.Duration `env:"HOST_WORK_SESSION_QUESTION_GRACE" envDefault:"20s"`
	// ListTimeout is HOST_WORK_SESSION_LIST_TIMEOUT; default 10s. The deadline of every listing
	// of the tmux sessions; a listing that does not answer in time is an unknown state.
	ListTimeout time.Duration `env:"HOST_WORK_SESSION_LIST_TIMEOUT" envDefault:"10s"`
	// FakeAskTrust is HOST_WORK_SESSIONS_FAKE_ASK_TRUST; default false. The
	// fake agent first asks a folder trust question (stand demonstration).
	FakeAskTrust bool `env:"HOST_WORK_SESSIONS_FAKE_ASK_TRUST" envDefault:"false"`
}

// LoadHostWorkSessions reads [HostWorkSessionsConfig].
func LoadHostWorkSessions() (HostWorkSessionsConfig, error) {
	var cfg HostWorkSessionsConfig
	if err := env.Parse(&cfg); err != nil {
		return HostWorkSessionsConfig{}, fmt.Errorf("parse environment: %w", err)
	}
	if cfg.InputTimeout <= 0 || cfg.QuestionGrace <= 0 || cfg.ListTimeout <= 0 {
		return HostWorkSessionsConfig{}, errors.New("HOST_WORK_SESSION_INPUT_TIMEOUT, HOST_WORK_SESSION_QUESTION_GRACE and HOST_WORK_SESSION_LIST_TIMEOUT must be positive")
	}
	return cfg, nil
}
