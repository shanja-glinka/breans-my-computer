package roletoolexec

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestTheWordWorkcoreStartsTheProgramOfThisComputer is D-179 item 2: the first word "workcore" starts the program of the
// computer itself — the running executable when it is that program, else the one beside it — never a program found on PATH,
// and the run gets the environment of its place.
func TestTheWordWorkcoreStartsTheProgramOfThisComputer(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	script := "#!/bin/sh\necho \"self:$0:$1:$" + EnvFolderMode + "\"\n"
	self := filepath.Join(dir, "release", SelfProgram)
	host := filepath.Join(dir, "release", "hostworker")
	decoy := filepath.Join(dir, "path", SelfProgram)
	for _, p := range []string{self, host, decoy} {
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(strings.Replace(script, "self:", filepath.Base(filepath.Dir(p))+":", 1)), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", filepath.Dir(decoy)+string(os.PathListSeparator)+os.Getenv("PATH"))
	defer func(old func() (string, error)) { selfExecutable = old }(selfExecutable)

	link := filepath.Join(dir, "link-to-host")
	if err := os.Symlink(host, link); err != nil {
		t.Fatal(err)
	}
	for name, exe := range map[string]string{"the work core itself": self, "the host worker beside it, through a link": link} {
		selfExecutable = func() (string, error) { return exe, nil }
		res, err := RunWithEnv(context.Background(), dir, []string{SelfProgram, "doc"}, []string{EnvFolderMode + "=read"}, 10*time.Second)
		if err != nil || res.ExitCode != 0 || strings.TrimSpace(res.Output) != "release:"+self+":doc:read" {
			t.Fatalf("%s: %+v %v", name, res, err)
		}
	}
	// Without the program beside the executable the run does not start, and PATH is not asked.
	selfExecutable = func() (string, error) { return filepath.Join(dir, "elsewhere", "hostworker"), nil }
	if err := os.MkdirAll(filepath.Join(dir, "elsewhere"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "elsewhere", "hostworker"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := Run(context.Background(), dir, []string{SelfProgram, "doc"}, 10*time.Second); !errors.Is(err, ErrTemplate) {
		t.Fatalf("no program beside: %v", err)
	}
	// Any other program is started as before.
	res, err := Run(context.Background(), dir, []string{"/bin/echo", "workcore"}, 10*time.Second)
	if err != nil || strings.TrimSpace(res.Output) != "workcore" {
		t.Fatalf("another program: %+v %v", res, err)
	}
}

// TestTheWordWorkcoreStartsOnlyTheDocAndVideoCommands is the review r4, finding 2, with D-196: the first word "workcore" starts
// the program of the computer only when the second word is "doc" or "video"; any other subcommand, or none, is refused before
// anything starts.
func TestTheWordWorkcoreStartsOnlyTheDocAndVideoCommands(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(dir, "started")
	self := filepath.Join(dir, SelfProgram)
	if err := os.WriteFile(self, []byte("#!/bin/sh\ntouch "+marker+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	defer func(old func() (string, error)) { selfExecutable = old }(selfExecutable)
	selfExecutable = func() (string, error) { return self, nil }
	for _, argv := range [][]string{{SelfProgram, "tools", "allow", "x"}, {SelfProgram, "send", "x"}, {SelfProgram}, {SelfProgram, "Doc"}, {SelfProgram, "Video"}, {SelfProgram, "serve"}} {
		if _, err := Run(context.Background(), dir, argv, 10*time.Second); !errors.Is(err, ErrSelfCommand) {
			t.Errorf("%q: %v", argv, err)
		}
	}
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("a refused command started the program")
	}
	if res, err := Run(context.Background(), dir, []string{SelfProgram, "doc", "read", "a.docx"}, 10*time.Second); err != nil || res.ExitCode != 0 {
		t.Fatalf("workcore doc: %+v %v", res, err)
	}
	if _, err := os.Stat(marker); err != nil {
		t.Fatal("workcore doc did not start the program")
	}
	if err := os.Remove(marker); err != nil {
		t.Fatal(err)
	}
	if res, err := Run(context.Background(), dir, []string{SelfProgram, "video", "look", "scene.js", "sheet"}, 10*time.Second); err != nil || res.ExitCode != 0 {
		t.Fatalf("workcore video: %+v %v", res, err)
	}
	if _, err := os.Stat(marker); err != nil {
		t.Fatal("workcore video did not start the program")
	}
}

// TestOnlyTheOperationsOfAnAgentOfWorkcoreMeetingStart is IMPL-117 item 2: the agent's operations of "workcore meeting" start;
// the owner's and the core's own, and the word alone, are refused before anything starts.
func TestOnlyTheOperationsOfAnAgentOfWorkcoreMeetingStart(t *testing.T) {
	defer func(old func() (string, error)) { selfExecutable = old }(selfExecutable)
	self := filepath.Join(t.TempDir(), SelfProgram)
	if err := os.WriteFile(self, []byte("#!/bin/sh\necho \"$2\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	selfExecutable = func() (string, error) { return self, nil }
	for _, op := range []string{"join", "status", "transcript", "leave", "save", "transcribe", "list"} {
		res, err := Run(context.Background(), t.TempDir(), []string{SelfProgram, "meeting", op}, 10*time.Second)
		if err != nil || strings.TrimSpace(res.Output) != op {
			t.Errorf("%s: %+v %v", op, res, err)
		}
	}
	for _, argv := range [][]string{
		{SelfProgram, "meeting"},
		{SelfProgram, "meeting", "run", "1"},
		{SelfProgram, "meeting", "setup"},
		{SelfProgram, "meeting", "signin", "meet"},
		{SelfProgram, "meeting", "doctor"},
		{SelfProgram, "meeting", "help"},
		{SelfProgram, "meeting", "--name=x", "join"},
		{SelfProgram, "Meeting", "list"},
	} {
		if _, err := Run(context.Background(), t.TempDir(), argv, 10*time.Second); !errors.Is(err, ErrSelfCommand) {
			t.Errorf("%q: %v", argv, err)
		}
	}
	// Where the data of the core lie is inherited by the program of this computer alone.
	inherited := []string{"PATH=/bin", "WORKCORE_DATA_DIR=/d", EnvScope + "=work:inherited", EnvOwnerLinks + "=https://x"}
	if got := strings.Join(environ(inherited, nil, true), " "); got != "PATH=/bin WORKCORE_DATA_DIR=/d" {
		t.Fatalf("the program of the computer: %s", got)
	}
	if got := strings.Join(environ(inherited, []string{EnvScope + "=work:w1"}, false), " "); got != "PATH=/bin" {
		t.Fatalf("another program: %s", got)
	}
}

// TestOnlyTheOperationsOfAnAgentOfWorkcoreProjectStart is D-223 item 2: an agent prepares, runs, checks, looks and waits; the process of a job
// belongs to the work core, and the one behind the guard to the kit.
func TestOnlyTheOperationsOfAnAgentOfWorkcoreProjectStart(t *testing.T) {
	defer func(old func() (string, error)) { selfExecutable = old }(selfExecutable)
	self := filepath.Join(t.TempDir(), SelfProgram)
	if err := os.WriteFile(self, []byte("#!/bin/sh\necho \"$2\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	selfExecutable = func() (string, error) { return self, nil }
	for _, op := range []string{"prepare", "run", "check", "look", "wait"} {
		res, err := Run(context.Background(), t.TempDir(), []string{SelfProgram, "project", op}, 10*time.Second)
		if err != nil || strings.TrimSpace(res.Output) != op {
			t.Errorf("%s: %+v %v", op, res, err)
		}
	}
	for _, argv := range [][]string{{SelfProgram, "project"}, {SelfProgram, "project", "exec", "1", "--from-core"}, {SelfProgram, "project", "inside", "--", "/bin/sh"}, {SelfProgram, "project", "sh"}} {
		if _, err := Run(context.Background(), t.TempDir(), argv, 10*time.Second); !errors.Is(err, ErrSelfCommand) {
			t.Errorf("%q: %v", argv, err)
		}
	}
}

// TestTheNamesOfThePlaceReachOnlyTheProgramOfTheComputer is finding 11: WORKCORE_TOOL_* given for a run reach only "workcore doc",
// and a value of them inherited from this process reaches no program.
func TestTheNamesOfThePlaceReachOnlyTheProgramOfTheComputer(t *testing.T) {
	inherited := []string{"PATH=/bin", EnvTurnDir + "=/inherited", EnvFolderMode + "=write", "HOME=/h"}
	given := []string{EnvFolderMode + "=read", EnvWorkFolder + "=/w", "LANG=C"}
	if got := strings.Join(environ(inherited, given, true), " "); got != "PATH=/bin HOME=/h "+EnvFolderMode+"=read "+EnvWorkFolder+"=/w LANG=C" {
		t.Fatalf("the program of the computer: %s", got)
	}
	if got := strings.Join(environ(inherited, given, false), " "); got != "PATH=/bin HOME=/h LANG=C" {
		t.Fatalf("another program: %s", got)
	}
	t.Setenv(EnvTurnDir, "/inherited")
	res, err := RunWithEnv(context.Background(), t.TempDir(), []string{"/usr/bin/env"}, []string{EnvFolderMode + "=read"}, 10*time.Second)
	if err != nil || strings.Contains(res.Output, "WORKCORE_TOOL_") || !strings.Contains(res.Output, "PATH=") {
		t.Fatalf("env of another program: %+v %v", res, err)
	}
}

func TestRoleCommandInheritsRuntimeSettingsWithoutHostSecrets(t *testing.T) {
	t.Setenv("DISPLAY", "synthetic-display")
	t.Setenv("HOST_PROVIDER_VAULT_KEY", "synthetic-credential")
	t.Setenv("HTTPS_PROXY", "synthetic-proxy")
	res, err := RunWithEnv(context.Background(), t.TempDir(), []string{
		"/bin/sh", "-c",
		`printf '%s|%s|%s|%s' "$DISPLAY" "$HOST_PROVIDER_VAULT_KEY" "$HTTPS_PROXY" "$EXTRA_CREDENTIAL"`,
	},
		[]string{"EXTRA_CREDENTIAL=synthetic-extra"}, 10*time.Second)
	if err != nil || res.Output != "synthetic-display|||" {
		t.Fatalf("unexpected synthetic environment response: exit %d, error %v, output bytes %d", res.ExitCode, err, len(res.Output))
	}
}
