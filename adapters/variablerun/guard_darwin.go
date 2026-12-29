package variablerun

import (
	"context"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/platform/appledev"
)

func listen(ctx context.Context, _ string) (net.Listener, string, error) {
	l, err := (&net.ListenConfig{}).Listen(ctx, "tcp4", "127.0.0.1:0")
	if err != nil {
		return nil, "", err
	}
	return l, l.Addr().String(), nil
}

// The children of a command stay in its sandbox. Only the program inside may
// signal all of them, and it ends them with the command, so a child can stop
// neither that program nor the sweep. No library is loaded from the writable
// folder: it would run under the name of that program. Flags and access lists
// could keep a file from being removed. The words and the environment of other
// processes stay closed, since they hold keys of other programs: macOS shows
// them unless both of its rules refuse. The certificate service stays closed,
// since it fetches addresses named by a certificate past the gate.
const profile = `(version 1)
(deny default)
(allow process-fork)
(allow process-exec
 (literal (param "HELPER")) (subpath (param "RUN"))
 (subpath "/bin") (subpath "/usr/bin")
 (subpath "/opt/homebrew/Cellar") (subpath "/opt/homebrew/lib") (subpath "/usr/local/Cellar") (subpath "/usr/local/bin") (subpath "/usr/local/lib"))
(allow signal (target self) (target children))
(allow signal (require-all (target same-sandbox) (process-path (param "HELPER"))))
(allow sysctl-read)
(deny sysctl-read (sysctl-name-prefix "kern.procargs"))
(deny process-info*)
(allow process-info* (target self))
(allow file-read-metadata)
(allow file-read*
 (literal "/") (literal (param "HELPER"))
 (subpath "/bin") (subpath "/usr/bin") (subpath "/usr/lib") (subpath "/usr/libexec") (subpath "/usr/share")
 (subpath "/System/Library") (subpath "/private/var/db/dyld")
 (literal "/private/var/select/sh") (subpath "/private/var/db/timezone") (literal "/private/var/db/xcode_select_link")
 (subpath "/opt/homebrew/bin") (subpath "/opt/homebrew/Cellar") (subpath "/opt/homebrew/opt") (subpath "/opt/homebrew/lib")
 (subpath "/opt/homebrew/etc/ca-certificates") (regex #"^/opt/homebrew/etc/openssl@[0-9.]+/(cert\.pem|openssl\.cnf)$")
 (subpath "/usr/local/bin") (subpath "/usr/local/Cellar") (subpath "/usr/local/opt") (subpath "/usr/local/lib")
 (subpath "/usr/local/etc/ca-certificates") (regex #"^/usr/local/etc/openssl@[0-9.]+/(cert\.pem|openssl\.cnf)$")
 (literal "/dev/null") (literal "/dev/zero") (literal "/dev/urandom") (literal "/dev/random") (subpath "/dev/fd")
 (literal "/private/etc/ssl/cert.pem") (literal "/private/etc/ssl/openssl.cnf"))
(allow file-write-data (literal "/dev/null") (literal "/dev/zero") (literal "/dev/stdout") (literal "/dev/stderr") (subpath "/dev/fd"))
(allow file-read* file-write* (subpath (param "RUN")))
(deny file-write-flags file-write-acl)
(deny file-map-executable (subpath (param "RUN")))
`

func guard(ctx context.Context, helper, root, proxy string, anyAddress bool) *exec.Cmd {
	var rules strings.Builder
	rules.WriteString(profile)
	params := []string{"-D", "HELPER=" + helper, "-D", "RUN=" + root}
	home, _ := os.UserHomeDir()
	bins, reads := homeTools(home)
	env := []string{"HOME=" + filepath.Join(root, "home"), "TMPDIR=" + filepath.Join(root, "tmp"), "GIT_CONFIG_NOSYSTEM=1"}
	if roots := systemRoots(ctx, root); roots != "" {
		for _, name := range []string{"SSL_CERT_FILE", "CURL_CA_BUNDLE", "GIT_SSL_CAINFO", "REQUESTS_CA_BUNDLE"} {
			env = append(env, name+"="+roots)
		}
	}
	if dir, _, programs := appledev.Find(); dir != "" {
		// Xcode keeps some of its libraries beside the folder of the tools.
		tools := dir
		if dir != appledev.CommandLineTools {
			tools = filepath.Dir(dir)
		}
		bins, reads = append(bins, programs...), append(reads, tools)
		env = append(env, "DEVELOPER_DIR="+dir)
	}
	// A path goes in as a parameter, never as text of the profile.
	for i, at := range reads {
		name := "TOOL" + strconv.Itoa(i)
		params = append(params, "-D", name+"="+at)
		rules.WriteString(`(allow process-exec file-read* (subpath (param "` + name + `")))
`)
	}
	switch {
	case anyAddress:
		rules.WriteString(`(allow network-outbound (remote ip "*:*") (literal "/private/var/run/mDNSResponder"))
(allow mach-lookup (global-name "com.apple.system.opendirectoryd.libinfo") (global-name "com.apple.trustd.agent") (global-name "com.apple.TrustEvaluationAgent"))
`)
	case proxy != "":
		_, port, err := net.SplitHostPort(proxy)
		if err != nil || strings.Trim(port, "0123456789") != "" {
			return nil
		}
		rules.WriteString(`(allow network-outbound (remote tcp "localhost:` + port + `"))
`)
	}
	path := append(append([]string{"/opt/homebrew/bin", "/usr/local/bin"}, bins...), "/usr/bin", "/bin")
	params = append(params, "-p", rules.String(), helper, "project", InsideCommand)
	cmd := exec.CommandContext(ctx, "/usr/bin/sandbox-exec", params...) //nolint:gosec // the helper beside the installed executable
	cmd.Dir = filepath.Join(root, "work")
	env = append(env, "PATH="+strings.Join(path, ":"))
	cmd.Env = env
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	return cmd
}

// systemRoots writes the public root certificates of macOS for the command. Its
// programs otherwise ask a system service about a root that is missing from the
// older list in /etc/ssl, and that service is closed to them.
func systemRoots(ctx context.Context, root string) string {
	out, err := exec.CommandContext(ctx, "/usr/bin/security", "find-certificate", "-a", "-p", "/System/Library/Keychains/SystemRootCertificates.keychain").Output()
	at := filepath.Join(root, "roots.pem")
	if err != nil || len(out) == 0 || os.WriteFile(at, out, 0o600) != nil {
		return ""
	}
	return at
}

func preventCoreDump() bool {
	return syscall.Setrlimit(syscall.RLIMIT_CORE, &syscall.Rlimit{}) == nil
}

// fenced reports that the sandbox is in force: no process of this person,
// the caller among them, can be signalled from here. It is asked before the
// command starts, so that a sweep can reach only what the command has started.
// A process that is just ending answers any signal, so one empty look decides:
// without the sandbox the caller itself would be there every time.
func fenced() bool {
	for range 5 {
		if pids, ok := reachable(); ok && len(pids) == 0 {
			return true
		}
		time.Sleep(10 * time.Millisecond)
	}
	return false
}

const darwinZombie = 5 // SZOMB of sys/proc.h

// reachable lists the living processes the sandbox lets this one signal.
func reachable() (pids []int, ok bool) {
	all, err := unix.SysctlKinfoProcSlice("kern.proc.uid", os.Getuid())
	if err != nil || len(all) == 0 {
		return nil, false
	}
	for i := range all {
		pid := int(all[i].Proc.P_pid)
		if pid > 1 && pid != os.Getpid() && all[i].Proc.P_stat != darwinZombie && syscall.Kill(pid, 0) == nil {
			pids = append(pids, pid)
		}
	}
	return pids, true
}

const sweepLimit = 5 * time.Second

// sweep ends every process of this sandbox until two looks in a row find none.
// A process that left the group or lost its parent is still in the sandbox.
func sweep() bool {
	for until, empty := time.Now().Add(sweepLimit), 0; empty < 2; {
		pids, ok := reachable()
		for _, pid := range pids {
			_ = syscall.Kill(pid, syscall.SIGKILL)
		}
		empty++
		if !ok || len(pids) > 0 {
			empty = 0
		}
		if time.Now().After(until) {
			return false
		}
	}
	return true
}

// enter returns the last step of the program inside: it removes the private
// folder itself, since the caller may be gone. Nothing else is writable here.
func enter(request) (leave func(), err error) {
	work, err := os.Getwd()
	root := filepath.Dir(work)
	if err != nil || filepath.Base(work) != "work" || !runFolderName(filepath.Base(root)) ||
		os.Getenv("HOME") != filepath.Join(root, "home") || os.Getenv("TMPDIR") != filepath.Join(root, "tmp") {
		return nil, errGuard
	}
	private, err := os.OpenRoot(root)
	if err != nil {
		return nil, err
	}
	return func() {
		// Retain the original directory handle even if the command moves files.
		clearFolder(private)
		_ = private.Close()
		// The folder above is closed, so the empty root goes by its own name.
		_ = os.Remove(root)
	}, nil
}
