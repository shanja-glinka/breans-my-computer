package worksession_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/worksession"
)

func launcher(shell string, usable ...string) *worksession.ShellLauncher {
	return worksession.NewShellLauncher(worksession.ShellLauncherConfig{
		Env: []string{"PATH=/opt/secret/bin", "SECRET_TOKEN=leak", "SSH_AUTH_SOCK=/tmp/agent", "TMUX=/tmp/tmux", "LC_CTYPE=en_US.UTF-8", "LANG=ru_RU.UTF-8", "BREANS_TOOL_TOKEN=x"},
		Account: func() (worksession.Account, error) {
			return worksession.Account{Name: "owner", Home: "/home/owner", Shell: shell}, nil
		},
		Usable: func(p string) bool { return slices.Contains(usable, p) },
	})
}

// TestShellArgvIsTheOwnersLoginShellInACleanEnvironment checks the pane's command: no sandbox, env -i with an explicit list, the shell of the
// user's record as a login, interactive shell, and nothing of the program's own environment except the locale.
func TestShellArgvIsTheOwnersLoginShellInACleanEnvironment(t *testing.T) {
	t.Parallel()
	argv, err := launcher("/bin/zsh", "/bin/zsh", "/bin/bash").ShellArgv("session-1")
	if err != nil {
		t.Fatal(err)
	}
	if argv[0] != "/usr/bin/env" || argv[1] != "-i" {
		t.Fatalf("the pane must start with env -i: %q", argv[:3])
	}
	if tail := argv[len(argv)-3:]; !slices.Equal(tail, []string{"/bin/zsh", "-l", "-i"}) {
		t.Fatalf("the pane must end with the login shell as a login, interactive shell: %q", tail)
	}
	line := strings.Join(argv, " ")
	for _, bad := range []string{"SECRET_TOKEN", "SSH_AUTH_SOCK", "leak", "/opt/secret", "TMUX", "BREANS_TOOL_TOKEN", "codex", "sandbox"} {
		if strings.Contains(line, bad) {
			t.Fatalf("the command names %q of the program's environment or a sandbox: %q", bad, argv)
		}
	}
	for _, want := range []string{
		"HOME=/home/owner", "USER=owner", "LOGNAME=owner", "SHELL=/bin/zsh", "TERM=xterm-256color", "PATH=/usr/bin:/bin:/usr/sbin:/sbin",
		"BREANS_WORK_SHELL=session-1", "LANG=ru_RU.UTF-8", "LC_CTYPE=en_US.UTF-8",
	} {
		if !slices.Contains(argv, want) {
			t.Fatalf("the explicit environment lacks %s: %q", want, argv)
		}
	}
	for _, id := range []string{"", "a b", "a=b", "a\nb"} {
		if _, err := launcher("/bin/zsh", "/bin/zsh").ShellArgv(id); err == nil {
			t.Fatalf("the id %q must be refused", id)
		}
	}
}

// TestShellFallsBackToBashWhenTheRecordedShellCannotBeUsed checks the shell choice: the recorded one when it is a program a person logs in
// with, else /bin/bash, else /bin/sh; tcsh gets -l alone.
func TestShellFallsBackToBashWhenTheRecordedShellCannotBeUsed(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		recorded string
		usable   []string
		want     string
	}{
		"recorded": {"/usr/bin/fish", []string{"/usr/bin/fish", "/bin/bash"}, "/usr/bin/fish"},
		"empty":    {"", []string{"/bin/bash"}, "/bin/bash"},
		"nologin":  {"/usr/sbin/nologin", []string{"/usr/sbin/nologin", "/bin/bash"}, "/bin/bash"},
		"missing":  {"/opt/gone/zsh", []string{"/bin/bash"}, "/bin/bash"},
		"relative": {"zsh", []string{"zsh", "/bin/bash"}, "/bin/bash"},
		"only sh":  {"/bin/zsh", []string{"/bin/sh"}, "/bin/sh"},
	} {
		argv, err := launcher(tc.recorded, tc.usable...).ShellArgv("s1")
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if got := argv[len(argv)-3]; got != tc.want {
			t.Fatalf("%s: shell %q, want %q (%q)", name, got, tc.want, argv)
		}
	}
	if _, err := launcher("/bin/zsh").ShellArgv("s1"); err == nil {
		t.Fatal("a computer without any login shell must refuse")
	}
	argv, err := launcher("/bin/tcsh", "/bin/tcsh").ShellArgv("s1")
	if err != nil || argv[len(argv)-1] != "-l" || argv[len(argv)-2] != "/bin/tcsh" {
		t.Fatalf("tcsh takes -l alone: %q %v", argv, err)
	}
}
