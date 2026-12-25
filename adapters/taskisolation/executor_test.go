package taskisolation_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/adapters/processhost"
	"github.com/shanja-glinka/agent-threads/services/main/internal/adapters/taskworkspace"
	task "github.com/shanja-glinka/agent-threads/services/main/internal/domain/instrumental"
	taskports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/instrumental"
	orchports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/taskisolation"
)

type processRunner struct{ calls int }

func (r *processRunner) Resolve(executable string) (orchports.Binary, error) {
	raw, err := os.ReadFile(executable)
	if err != nil {
		return orchports.Binary{}, err
	}
	digest := sha256.Sum256(raw)
	return orchports.Binary{Path: executable, Digest: hex.EncodeToString(digest[:])}, nil
}

func (r *processRunner) Run(ctx context.Context, p orchports.Process) ([]byte, error) {
	r.calls++
	return processhost.Run(ctx, processhost.Config{Command: p.Argv, Grace: p.Grace, MaxOutput: p.MaxOutput, MaxRSSKB: p.MaxRSSKB, Env: p.Env, Dir: p.Dir}, p.Stdin)
}

type workspace struct{}

func (workspace) Path() string          { return "/tmp/nonexistent-fixture" }
func (workspace) ResourceBounded() bool { return false }
func (workspace) Capture(context.Context) (task.Snapshot, error) {
	return task.Snapshot{}, task.ErrUnsupported
}
func (workspace) Close() error { return nil }

func TestUnsupportedPlatformOrUnboundedWorkspaceNeverStartsProcess(t *testing.T) {
	runner := &processRunner{}
	binary := orchports.Binary{Path: "/bin/true", Digest: task.Digest([]byte("fake-pin"))}
	executor, err := taskisolation.New(runner, taskisolation.Config{SystemdRun: binary, Bubblewrap: binary, ReadOnlyRoots: []string{"/usr"}, Tools: []taskisolation.Tool{{ID: "fixture", Argv: []string{binary.Path}, Binary: binary}}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := executor.Execute(context.Background(), task.Task{}, workspace{}, taskports.Request{}); !errors.Is(err, task.ErrUnsupported) || runner.calls != 0 {
		t.Fatalf("unsafe fallback: calls=%d err=%v", runner.calls, err)
	}
}

func TestRuntimeRootsCannotExposeCredentialsOrAnotherTenant(t *testing.T) {
	binary := orchports.Binary{Path: "/bin/true", Digest: task.Digest([]byte("fake-pin"))}
	for _, root := range []string{"/", "/home", "/root", "/Users", "/etc", "/var", "/work", "/usr/../home"} {
		if _, err := taskisolation.New(&processRunner{}, taskisolation.Config{SystemdRun: binary, Bubblewrap: binary, ReadOnlyRoots: []string{root}, Tools: []taskisolation.Tool{{ID: "fixture", Argv: []string{binary.Path}, Binary: binary}}}); !errors.Is(err, task.ErrDenied) {
			t.Fatalf("unsafe runtime root %s: %v", root, err)
		}
	}
}

func TestLinuxActualNamespacesDenyForeignFilesNetworkAndOutsideScopeWrites(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("Linux namespace proof requires separate Linux fixture")
	}
	if os.Geteuid() != 0 {
		// The fixture plants /root/task-foreign-secret, which only root can write; without root the
		// proof cannot tell a sandbox leak from a fixture that never ran.
		t.Skip("Linux namespace proof needs root: the fixture plants /root/task-foreign-secret")
	}
	runner := &processRunner{}
	systemd, err := runner.Resolve("/usr/bin/systemd-run")
	if err != nil {
		t.Fatal(err)
	}
	bubblewrap, err := runner.Resolve("/usr/bin/bwrap")
	if err != nil {
		t.Fatal(err)
	}
	sh, err := runner.Resolve("/bin/sh")
	if err != nil {
		t.Fatal(err)
	}
	// This is a deployment-owned synthetic tool, never user-provided argv.
	script := `test ! -e /root/task-foreign-secret || exit 31; test ! -e /etc/passwd || exit 32; test ! -e /proc/1/root/root/task-foreign-secret || exit 33; if touch /work/forbidden 2>/dev/null; then exit 34; fi; test ! -e /sys/fs/cgroup || exit 35; test ! -e /run/dbus/system_bus_socket || exit 36; cat /proc/net/route | grep -q '00000000' && exit 37; printf 'changed' > /work/src/result.txt; printf '{"ok":true}'`
	// The dynamic loader of x86-64 hosts lives in /lib64; without that root the sandbox has no
	// ld-linux and /bin/sh cannot start. A host without /lib64 has no such loader to bind.
	roots := []string{"/usr", "/bin", "/lib"}
	if _, err := os.Stat("/lib64"); err == nil {
		roots = append(roots, "/lib64")
	}
	executor, err := taskisolation.New(runner, taskisolation.Config{SystemdRun: systemd, Bubblewrap: bubblewrap, ReadOnlyRoots: roots, Tools: []taskisolation.Tool{{ID: "fixture", Argv: []string{sh.Path, "-c", script}, Binary: sh}}})
	if err != nil {
		t.Fatal(err)
	}
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(root, 0o700); err != nil {
		t.Fatal(err)
	}
	files, err := taskworkspace.New(root)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = files.Close() }()
	accepted := task.Task{ID: "task", RootID: "task", Version: 1, ConnectionID: "own", CLIGrantID: "admin", BaselineRevision: "base", Intent: "synthetic namespace proof", Scope: task.Scope{OwnerID: "owner", ProjectID: "project", Paths: []string{"src"}, Tools: []string{"fixture"}}, Bounds: task.Bounds{MaxFiles: 8, MaxWorkspaceBytes: 1 << 20, MaxOutputBytes: 4096, TimeoutMS: 10000, MaxRSSMB: 64, MaxProcesses: 16, MaxDepth: 1}}
	accepted.Workspace = task.Snapshot{TaskID: accepted.ID, OwnerID: "owner", ProjectID: "project", BaselineRevision: "base"}
	if err := accepted.Workspace.Seal(); err != nil {
		t.Fatal(err)
	}
	lease, err := files.Restore(context.Background(), accepted)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = lease.Close() }()
	if err := os.WriteFile("/root/task-foreign-secret", []byte("forbidden"), 0o600); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.Remove("/root/task-foreign-secret") }()
	result, err := executor.Execute(context.Background(), accepted, lease, taskports.Request{Tool: "fixture", Input: json.RawMessage(`{}`)})
	if err != nil || !result.Stopped || string(result.Output) != `{"ok":true}` {
		t.Fatalf("real sandbox: %+v %v", result, err)
	}
	next, err := lease.Capture(context.Background())
	if err != nil || len(next.Files) != 1 || string(next.Files[0].Data) != "changed" {
		t.Fatalf("real artifact: %+v %v", next, err)
	}
	// Kernel tmpfs capacity fails the write before a malicious tool can grow it.
	f, err := os.OpenFile(filepath.Join(lease.Path(), "src", "oversize"), os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	_, err = f.Write(make([]byte, 2<<20))
	_ = f.Close()
	if err == nil {
		t.Fatal("kernel workspace byte bound was absent")
	}
}
