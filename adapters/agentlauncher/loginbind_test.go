package agentlauncher

import (
	"slices"
	"testing"

	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
)

// A login-bound Codex run names its provider, its journals and the session home and CLI folder
// of one session root; the launcher never receives the principal folder as a home (IMPL-059 B2b).
func TestLoginBoundCommandCarriesBindJournalsAndSessionHomes(t *testing.T) {
	t.Parallel()
	l := New(Config{Sudo: "/usr/bin/sudo", Launcher: "/launch", Sessions: "/state/sessions"})
	p := ports.Process{
		Principal: "h-codex", LoginBind: "codex", Journals: []string{"/state/sessions/b/journal/sessions"},
		Env:  []string{"HOME=/state/sessions/b/home", "CODEX_HOME=/state/sessions/b/attempts/" + NewTurnID() + "/cli"},
		Argv: []string{"/cli/codex"}, Dir: "/state/sessions/b/work",
	}
	argv, _, err := l.Command(p, "t", 1024)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range [][]string{{"--principal", "h-codex"}, {"--login-bind", "codex"}, {"--journal", "/state/sessions/b/journal/sessions"}} {
		if i := slices.Index(argv, want[0]); i < 0 || argv[i+1] != want[1] {
			t.Fatalf("argv lacks %v: %q", want, argv)
		}
	}
}

func TestLoginBoundCommandRefusesHomesOutsideTheSessionTreeAndOtherProviders(t *testing.T) {
	t.Parallel()
	l := New(Config{Sudo: "/usr/bin/sudo", Launcher: "/launch", Sessions: "/state/sessions"})
	base := ports.Process{Principal: "h-codex", LoginBind: "codex", Argv: []string{"/cli/codex"}}
	for name, mutate := range map[string]func(*ports.Process){
		"principal folder as CODEX_HOME": func(p *ports.Process) {
			p.Env = []string{"HOME=/state/sessions/b/home", "CODEX_HOME=/state/principals/h-codex"}
		},
		"principal folder as HOME": func(p *ports.Process) {
			p.Env = []string{"HOME=/state/principals/h-codex", "CODEX_HOME=/state/sessions/b/home/.codex"}
		},
		"dotdot in HOME": func(p *ports.Process) {
			p.Env = []string{"HOME=/state/sessions/../principals/x", "CODEX_HOME=/state/sessions/b/home/.codex"}
		},
		"journal outside": func(p *ports.Process) { p.Journals = []string{"/state/other/sessions"} },
		"gemini":          func(p *ports.Process) { p.LoginBind = "gemini" },
		"no principal":    func(p *ports.Process) { p.Principal = "" },
	} {
		p := base
		mutate(&p)
		if _, _, err := l.Command(p, "t", 1); err == nil {
			t.Errorf("%s: the launcher call must be refused", name)
		}
	}
}

// A login-bound Claude run (IMPL-059 B2b-2) names its provider and the journal of its projects, and
// takes HOME and CLAUDE_CONFIG_DIR inside the session tree only; the principal's folder is refused
// as a home, and the OAuth token names (which stop Claude from watching its login file) are never
// handed to the unit through the environment.
func TestLoginBoundClaudeCommandCarriesTheBindAndRefusesTokensAndPrincipalHomes(t *testing.T) {
	t.Parallel()
	l := New(Config{Sudo: "/usr/bin/sudo", Launcher: "/launch", Sessions: "/state/sessions"})
	turn := NewTurnID()
	base := ports.Process{
		Principal: "h-claude", LoginBind: "claude", Journals: []string{"/state/sessions/b/journal/projects"},
		Env:  []string{"HOME=/state/sessions/b/home", "CLAUDE_CONFIG_DIR=/state/sessions/b/attempts/" + turn + "/cli", "LANG=C.UTF-8"},
		Argv: []string{"/cli/claude"}, Dir: "/state/sessions/b/work",
	}
	argv, _, err := l.Command(base, "t", 1024)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range [][]string{{"--principal", "h-claude"}, {"--login-bind", "claude"}, {"--journal", "/state/sessions/b/journal/projects"}, {"--env", "CLAUDE_CONFIG_DIR=/state/sessions/b/attempts/" + turn + "/cli"}, {"--env", "HOME=/state/sessions/b/home"}} {
		if i := slices.Index(argv, want[0]); i < 0 || !slices.Contains(argv[i:], want[1]) {
			t.Fatalf("argv lacks %v: %q", want, argv)
		}
	}
	for name, env := range map[string][]string{
		"principal folder as CLAUDE_CONFIG_DIR": {"HOME=/state/sessions/b/home", "CLAUDE_CONFIG_DIR=/state/principals/h-claude"},
		"principal folder as HOME":              {"HOME=/state/principals/h-claude", "CLAUDE_CONFIG_DIR=/state/sessions/b/home/.claude"},
		"oauth token":                           {"HOME=/state/sessions/b/home", "CLAUDE_CODE_OAUTH_TOKEN=x"},
		"oauth token descriptor":                {"HOME=/state/sessions/b/home", "CLAUDE_CODE_OAUTH_TOKEN_FILE_DESCRIPTOR=3"},
	} {
		p := base
		p.Env = env
		if _, _, err := l.Command(p, "t", 1); err == nil {
			t.Errorf("%s: the launcher call must be refused", name)
		}
	}
}

// Without a login bind the call keeps its older form (Claude and the own-key runs).
func TestCommandWithoutLoginBindHasNoBindFlags(t *testing.T) {
	t.Parallel()
	l := New(Config{Sudo: "/usr/bin/sudo", Launcher: "/launch", Sessions: "/state/sessions"})
	argv, _, err := l.Command(ports.Process{Principal: "h-claude", Env: []string{"CLAUDE_CONFIG_DIR=/p/h-claude"}, Argv: []string{"/cli/claude"}}, "t", 1)
	if err != nil {
		t.Fatal(err)
	}
	if slices.Contains(argv, "--login-bind") || slices.Contains(argv, "--journal") {
		t.Fatalf("argv %q", argv)
	}
}
