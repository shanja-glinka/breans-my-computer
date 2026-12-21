package worksession

import (
	"bufio"
	"context"
	"errors"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
)

// Account is the record of the user who runs the program: the identity the terminal of a work starts as.
type Account struct {
	// Name is the login name; Home the home directory; Shell the login shell the system records for the user (may be empty).
	Name, Home, Shell string
}

// LookupAccount reads the account of the current user: the name and the home from the system, the login shell from the user record
// (the passwd file on Linux, the directory service on macOS). A shell it cannot read stays empty and the launcher falls back.
func LookupAccount() (Account, error) {
	u, err := user.Current()
	if err != nil {
		return Account{}, err
	}
	a := Account{Name: u.Username, Home: u.HomeDir}
	if a.Home == "" {
		a.Home, _ = os.UserHomeDir()
	}
	a.Shell = recordedShell(a.Name)
	return a, nil
}

// recordedShell returns the login shell of the user's own record, "" when the record cannot be read.
func recordedShell(name string) string {
	switch runtime.GOOS {
	case "linux":
		f, err := os.Open("/etc/passwd")
		if err != nil {
			return ""
		}
		defer func() { _ = f.Close() }()
		sc := bufio.NewScanner(f)
		for sc.Scan() {
			fields := strings.Split(sc.Text(), ":")
			if len(fields) >= 7 && fields[0] == name {
				return fields[6]
			}
		}
	case "darwin":
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		out, err := exec.CommandContext(ctx, "/usr/bin/dscl", ".", "-read", "/Users/"+name, "UserShell").Output() //nolint:gosec // fixed program; the name is the current user's own login
		if err != nil {
			return ""
		}
		if _, v, ok := strings.Cut(strings.TrimSpace(string(out)), ":"); ok {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

// ShellLauncherConfig configures [ShellLauncher]; zero values take the real system.
type ShellLauncherConfig struct {
	// Env is the program's own environment; only the locale (LANG, LC_*) is taken from it.
	Env []string
	// Account reads the account the terminal starts as; nil uses [LookupAccount].
	Account func() (Account, error)
	// Usable reports whether a path is an executable file the terminal may start; nil checks the file system.
	Usable func(path string) bool
}

// ShellLauncher builds the command of the terminal of a work: the owner's own login shell, interactive, in a clean environment. It is
// no sandbox: the owner has chosen to have a real terminal on the computer, with their rights, write and network.
type ShellLauncher struct {
	env     []string
	account func() (Account, error)
	usable  func(string) bool
}

var _ ports.WorkShellLauncher = (*ShellLauncher)(nil)

// NewShellLauncher returns a launcher.
func NewShellLauncher(cfg ShellLauncherConfig) *ShellLauncher {
	l := &ShellLauncher{env: cfg.Env, account: cfg.Account, usable: cfg.Usable}
	if l.account == nil {
		l.account = LookupAccount
	}
	if l.usable == nil {
		l.usable = usableFile
	}
	return l
}

func usableFile(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular() && info.Mode().Perm()&0o111 != 0
}

// defaultPath is the PATH of the system by default, before the login shell loads the profile of the user (path_helper and /etc/profile add the rest).
const defaultPath = "/usr/bin:/bin:/usr/sbin:/sbin"

// Account returns the account the terminal starts as.
func (l *ShellLauncher) Account() (Account, error) { return l.account() }

// Shell returns the login shell of the account: the recorded one when it is a usable program that lets a person log in, else /bin/bash,
// else /bin/sh.
func (l *ShellLauncher) Shell(a Account) (string, error) {
	recorded := a.Shell
	switch base := filepath.Base(recorded); {
	case recorded == "", !filepath.IsAbs(recorded), base == "nologin", base == "false", base == "true", strings.ContainsAny(recorded, "\x00\n= "):
	case l.usable(recorded):
		return recorded, nil
	}
	for _, fallback := range []string{"/bin/bash", "/bin/sh"} {
		if l.usable(fallback) {
			return fallback, nil
		}
	}
	return "", errors.New("no login shell")
}

// ShellArgv implements [ports.WorkShellLauncher].
func (l *ShellLauncher) ShellArgv(id string) ([]string, error) {
	if id == "" || strings.ContainsAny(id, "\x00\n= \t") {
		return nil, errors.New("shell without a clean id")
	}
	a, err := l.account()
	if err != nil {
		return nil, err
	}
	if a.Name == "" || !filepath.IsAbs(a.Home) || strings.ContainsAny(a.Name+a.Home, "\x00\n") {
		return nil, errors.New("the account has no name or no home")
	}
	shell, err := l.Shell(a)
	if err != nil {
		return nil, err
	}
	env := []string{
		"HOME=" + a.Home, "USER=" + a.Name, "LOGNAME=" + a.Name, "SHELL=" + shell, "TERM=xterm-256color", "PATH=" + defaultPath,
		"BREANS_WORK_SHELL=" + id,
	}
	env = append(env, l.locale()...)
	argv := append([]string{"/usr/bin/env", "-i"}, env...)
	argv = append(argv, shell)
	// csh and tcsh take -l only alone; every other shell takes a login, interactive start as -l -i.
	if base := filepath.Base(shell); base == "csh" || base == "tcsh" {
		return append(argv, "-l"), nil
	}
	return append(argv, "-l", "-i"), nil
}

// locale returns the locale of the program (LANG and LC_*), or a UTF-8 default: the only variables besides the account's own that
// the terminal takes from the program.
func (l *ShellLauncher) locale() []string {
	var out []string
	hasLang := false
	for _, kv := range l.env {
		k, v, ok := strings.Cut(kv, "=")
		if !ok || (k != "LANG" && !strings.HasPrefix(k, "LC_")) || v == "" || strings.ContainsAny(v, "\x00\n") {
			continue
		}
		hasLang = hasLang || k == "LANG"
		out = append(out, k+"="+v)
	}
	if !hasLang {
		def := "C.UTF-8"
		if runtime.GOOS == "darwin" {
			def = "en_US.UTF-8"
		}
		out = append(out, "LANG="+def)
	}
	return out
}
