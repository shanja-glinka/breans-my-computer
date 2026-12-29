package variablerun

import (
	"context"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/platform/tlshello"
)

const (
	proxyAddress = "127.0.0.1:3128"
	proxySocket  = "/run/out.sock"
	workFolder   = "/work"
	sourceFolder = "/run/source"
)

func listen(ctx context.Context, root string) (net.Listener, string, error) {
	l, err := (&net.ListenConfig{}).Listen(ctx, "unix", filepath.Join(root, "gate"))
	return l, proxyAddress, err
}

func guard(ctx context.Context, helper, root, proxy string, anyAddress bool) *exec.Cmd {
	// The root of the namespace is in memory, and so are the working, home and
	// temporary folders: they vanish with the last process. Make the supervisor
	// PID 1 so descendants cannot kill or stop it, and its exit ends the namespace.
	args := []string{
		"--unshare-all", "--as-pid-1", "--die-with-parent", "--new-session", "--cap-drop", "ALL",
		"--dev", "/dev", "--tmpfs", "/tmp", "--dir", "/tmp/home", "--dir", "/tmp/temp", "--dir", workFolder,
		"--ro-bind", helper, "/run/workcore", "--ro-bind", filepath.Join(root, "work"), sourceFolder,
	}
	// Keep the host home, general configuration, service sockets and procfs out.
	for _, name := range []string{
		"/bin", "/lib", "/lib64", "/usr/bin", "/usr/lib", "/usr/lib64", "/usr/libexec", "/usr/share", "/usr/local/bin", "/usr/local/lib",
		"/etc/alternatives", "/etc/ld.so.cache", "/etc/ssl/certs", "/etc/ssl/openssl.cnf", "/etc/pki/tls/certs", "/etc/pki/tls/cert.pem", "/etc/pki/ca-trust/extracted",
	} {
		args = append(args, "--ro-bind-try", name, name)
	}
	home, _ := os.UserHomeDir()
	bins, reads := homeTools(home)
	for _, name := range reads {
		args = append(args, "--ro-bind-try", name, name)
	}
	switch {
	case anyAddress:
		args = append(args, "--share-net", "--ro-bind-try", "/etc/resolv.conf", "/etc/resolv.conf", "--ro-bind-try", "/etc/hosts", "/etc/hosts")
	case proxy != "":
		args = append(args, "--ro-bind", filepath.Join(root, "gate"), proxySocket)
	}
	args = append(args, "--chdir", workFolder, "--", "/run/workcore", "project", InsideCommand)
	cmd := exec.CommandContext(ctx, "/usr/bin/bwrap", args...) //nolint:gosec // fixed sandbox and generated mounts only
	cmd.Dir = root
	path := append(append([]string{"/usr/local/bin"}, bins...), "/usr/bin", "/bin")
	cmd.Env = []string{"PATH=" + strings.Join(path, ":"), "HOME=/tmp/home", "TMPDIR=/tmp/temp", "GIT_CONFIG_NOSYSTEM=1"}
	return cmd
}

// Linux fs/coredump.c rejects limit == 1 before invoking a pipe helper (its
// recursion guard). A file needs at least binfmt->min_coredump, which is
// ELF_EXEC_PAGESIZE in fs/binfmt_elf.c. Zero alone would not block a pipe.
// https://codebrowser.dev/linux/linux/fs/coredump.c.html#978
func preventCoreDump() bool {
	return syscall.Setrlimit(syscall.RLIMIT_CORE, &syscall.Rlimit{Cur: 1, Max: 1}) == nil
}

// fenced requires both the namespace init role and the private source mount.
func fenced() bool {
	info, err := os.Stat(sourceFolder)
	return os.Getpid() == 1 && err == nil && info.IsDir()
}

// sweep has nothing to do: the PID namespace ends with the program inside, and
// the kernel then kills every process that is left in it.
func sweep() bool { return true }

func enter(r request) (leave func(), err error) {
	if err := os.CopyFS(workFolder, os.DirFS(sourceFolder)); err != nil {
		return nil, err
	}
	if r.Proxy == "" {
		return func() {}, nil
	}
	if r.Proxy != proxyAddress {
		return nil, errRefused
	}
	l, err := net.Listen("tcp4", proxyAddress) //nolint:noctx // lives inside the PID namespace for this command
	if err != nil {
		return nil, err
	}
	go forward(l)
	return func() { _ = l.Close() }, nil
}

func forward(l net.Listener) {
	for {
		conn, err := l.Accept()
		if err != nil {
			return
		}
		go func() {
			up, err := net.Dial("unix", proxySocket) //nolint:noctx // the only socket mounted by the guard
			if err != nil {
				_ = conn.Close()
				return
			}
			tlshello.Join(conn, up)
		}()
	}
}
