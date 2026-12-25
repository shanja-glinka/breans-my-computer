package codexcli_test

import (
	"context"
	"testing"

	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/codexcli"
)

type versionRunner struct{}

func (versionRunner) Resolve(string) (ports.Binary, error) {
	return ports.Binary{Path: "/bin/codex", Digest: "d"}, nil
}

func (versionRunner) Run(context.Context, ports.Process) ([]byte, error) {
	return []byte("codex-cli " + codexcli.PinnedVersion + "\n"), nil
}

func TestCodexIsBlockedWithoutProcessIsolation(t *testing.T) {
	t.Parallel()
	caps, err := codexcli.New(codexcli.Config{Bin: "codex", Runner: versionRunner{}}).Probe(context.Background())
	if err != nil || caps.Blocked == "" {
		t.Fatalf("the shell tool can read host secrets: route must be blocked: %+v %v", caps, err)
	}
	caps, _ = codexcli.New(codexcli.Config{Bin: "codex", Runner: versionRunner{}, Isolated: true}).Probe(context.Background())
	if caps.Blocked != "" {
		t.Fatalf("isolated pinned codex is allowed: %+v", caps)
	}
}
