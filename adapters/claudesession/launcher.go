package claudesession

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"net"
	"os"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/adapters/clock"
	"github.com/shanja-glinka/agent-threads/services/main/internal/adapters/idgen"
	coreports "github.com/shanja-glinka/agent-threads/services/main/internal/ports"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
)

const (
	// defaultGrace is the delay between TERM and KILL when Config leaves Grace zero.
	defaultGrace = 5 * time.Second
	// defaultResumeWindow is how long a resume waits for its process to refuse the session when Config leaves ResumeWindow zero.
	defaultResumeWindow = 3 * time.Second
	// maxOutput is the stdout bound handed to the process runner. The runner keeps its count in an int64 one above the bound, so
	// MaxInt-1 is the largest value that keeps a long-lived process running (as in codexappserver).
	maxOutput = math.MaxInt - 1
	// maxLine bounds one line of a process output: a stream-json event carries a whole message or a whole tool result.
	maxLine = 16 << 20
	// tokenBytes is the size of the random bearer token of the MCP listener; it travels hex-encoded.
	tokenBytes = 32
	// dirPrefix names the private directory of one server.
	dirPrefix = "claudesession-"
)

// Config is the setup of a [Launcher].
type Config struct {
	// Sessions starts a thread. Hands require StartTracked with the same arguments as StartWithFiles.
	// StartTracked must pin the executable and return a session that can prove EndTree.
	Sessions ports.SessionRunner
	// Grace is the delay between TERM and KILL when a process is closed; zero means 5 seconds.
	Grace time.Duration
	// ResumeWindow is how long a resume waits for an early process refusal after verifying its journal. Zero means 3 seconds.
	ResumeWindow time.Duration
	// ToolWait is how long a tool request waits for the line of its call in the output of the CLI. Zero means 3 seconds.
	ToolWait time.Duration
	// BeforeSpawn checks whether a CLI process may start. It runs immediately before each launch and may run concurrently.
	BeforeSpawn func(context.Context) error
	// BeforeHandsSpawn checks that local policy cannot override the hands permission profile.
	BeforeHandsSpawn func(context.Context) error
	// IDs generates session and control request IDs. Nil uses random UUIDs.
	IDs coreports.IDGenerator
	// Clock timestamps events. Nil uses the system clock.
	Clock coreports.Clock
}

// Launcher implements [ports.AgentServerLauncher] with live "claude -p" sessions over stream-json.
type Launcher struct {
	cfg Config
}

var _ ports.AgentServerLauncher = (*Launcher)(nil)

// NewLauncher returns a launcher that starts the processes of its threads through cfg.Sessions.
func NewLauncher(cfg Config) (*Launcher, error) {
	if cfg.Sessions == nil {
		return nil, errors.New("claude session runner required")
	}
	if cfg.Grace <= 0 {
		cfg.Grace = defaultGrace
	}
	if cfg.ResumeWindow <= 0 {
		cfg.ResumeWindow = defaultResumeWindow
	}
	if cfg.ToolWait <= 0 {
		cfg.ToolWait = toolCorrelationTimeout
	}
	if cfg.IDs == nil {
		cfg.IDs = idgen.NewRandom()
	}
	if cfg.Clock == nil {
		cfg.Clock = clock.NewSystem()
	}
	return &Launcher{cfg: cfg}, nil
}

// Launch opens the server for spec: a private directory for its files (mode 0700, under spec.Dir or the temporary directory),
// a loopback MCP listener on 127.0.0.1 guarded by a random bearer token, and no process. Each thread starts its own process.
// ctx bounds the setup only; the server ends with [ports.AgentServer.Close].
func (l *Launcher) Launch(ctx context.Context, spec ports.AgentServerSpec) (ports.AgentServer, error) {
	if spec.Bin == "" {
		return nil, errors.Join(ports.ErrNotStarted, errors.New("claude binary is empty"))
	}
	base := spec.Dir
	if base == "" {
		base = os.TempDir()
	}
	privDir, err := os.MkdirTemp(base, dirPrefix)
	if err != nil {
		return nil, fmt.Errorf("claude session directory: %w", err)
	}
	key := make([]byte, tokenBytes)
	if _, err := rand.Read(key); err != nil {
		return nil, errors.Join(errors.New("claude session token"), os.RemoveAll(privDir))
	}
	var lc net.ListenConfig
	ln, err := lc.Listen(ctx, "tcp", "127.0.0.1:0")
	if err != nil {
		return nil, errors.Join(errors.New("claude MCP listener"), os.RemoveAll(privDir))
	}
	return newServer(l.cfg, spec, privDir, ln, hex.EncodeToString(key)), nil
}
