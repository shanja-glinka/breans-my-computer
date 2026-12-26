//go:build cliproof

package claudecli_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/adapters/processhost"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/claudecli"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/claudesession"
)

type handsProofRunner struct{}

// Start rejects an untracked launch in the real CLI proof.
func (handsProofRunner) Start(context.Context, ports.Process) (ports.Session, error) {
	return nil, ports.ErrNotStarted
}

// StartTracked runs the exact executable resolved by the test and tracks the process tree.
func (handsProofRunner) StartTracked(ctx context.Context, p ports.Process, files []*os.File) (ports.Session, error) {
	return processhost.StartWithFiles(ctx, processhost.Config{
		Command: p.Argv, Env: p.Env, Dir: p.Dir, Grace: time.Second, MaxOutput: p.MaxOutput,
		MaxLine: p.MaxLineBytes, TrackTree: true,
	}, files)
}

func TestCLIClaudeHands(t *testing.T) {
	bin, err := exec.LookPath("claude")
	if err != nil {
		t.Fatal(err)
	}
	bin, err = filepath.EvalSymlinks(bin)
	if err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(bin)
	if err != nil {
		t.Fatal(err)
	}
	h := sha256.New()
	_, copyErr := io.Copy(h, f)
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	if copyErr != nil {
		t.Fatal(copyErr)
	}
	launcher, err := claudesession.NewLauncher(claudesession.Config{
		Sessions: handsProofRunner{}, BeforeHandsSpawn: claudecli.AssistantHandsCheck,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := claudecli.ProbeHands(t.Context(), ports.Binary{Path: bin, Digest: "sha256:" + hex.EncodeToString(h.Sum(nil))}, t.TempDir(), "/usr/bin:/bin", launcher); err != nil {
		t.Fatal(err)
	}
}
