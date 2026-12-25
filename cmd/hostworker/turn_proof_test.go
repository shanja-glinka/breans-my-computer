package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	orch "github.com/shanja-glinka/agent-threads/services/main/internal/domain/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/platform/logging"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/agentlauncher"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/hostworker"
)

// IMPL-059 B7: the proof of interrupted turns is the first step after the launcher contract,
// before the legacy sessions, the migration and the hold retry; a refused contract runs none.
func TestStartupProvesTurnsFirstAndOnlyForAVerifiedLauncher(t *testing.T) {
	var ran []string
	step := func(name string) func(context.Context) { return func(context.Context) { ran = append(ran, name) } }
	stage := startupStage{
		Verify:  launcherVerifier(contractLauncher(t, "breans-login-store-v3"), true),
		Prove:   func(context.Context) error { ran = append(ran, "prove"); return nil },
		Retire:  func(context.Context) []string { ran = append(ran, "retire"); return nil },
		Migrate: step("migrate"),
		Release: step("release"),
	}
	if err := stage.run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(ran, []string{"prove", "retire", "migrate", "release"}) {
		t.Fatalf("steps %v", ran)
	}
	ran = nil
	stage.Verify = launcherVerifier(contractLauncher(t, "breans-login-store-v1"), true)
	if err := stage.run(context.Background()); err == nil || len(ran) != 0 {
		t.Fatalf("a v1 launcher has no absence marks: err %v, steps %v", err, ran)
	}
}

// A journal that cannot be listed leaves nobody knowing which principals own an unfinished unit:
// the start is refused and none of the later steps runs.
func TestStartupRefusedWhenTheInterruptedTurnsCannotBeListed(t *testing.T) {
	var ran []string
	step := func(name string) func(context.Context) { return func(context.Context) { ran = append(ran, name) } }
	cause := errors.New("journal unreadable")
	stage := startupStage{
		Prove:   func(context.Context) error { return cause },
		Retire:  func(context.Context) []string { ran = append(ran, "retire"); return nil },
		Migrate: step("migrate"),
		Release: step("release"),
	}
	if err := stage.run(context.Background()); !errors.Is(err, cause) || len(ran) != 0 {
		t.Fatalf("err %v, steps %v; want the start refused before any step", err, ran)
	}
}

// The use cases may not import platform/logging, so they repeat its event names; this pins every
// copy to the canonical constant.
func TestUseCaseEventNamesMatchThePlatformConstants(t *testing.T) {
	for name, pair := range map[string][2]string{
		"EventKey":                          {hostworker.EventKey, logging.EventKey},
		"EventTurnProofsNotListed":          {hostworker.EventTurnProofsNotListed, logging.EventTurnProofsNotListed},
		"EventTurnEndUnproven":              {hostworker.EventTurnEndUnproven, logging.EventTurnEndUnproven},
		"EventTurnProofStoreFull":           {hostworker.EventTurnProofStoreFull, logging.EventTurnProofStoreFull},
		"EventTurnEndProven":                {hostworker.EventTurnEndProven, logging.EventTurnEndProven},
		"EventTurnGoneNotRecorded":          {hostworker.EventTurnGoneNotRecorded, logging.EventTurnGoneNotRecorded},
		"EventToolKeyFilesNotSwept":         {hostworker.EventToolKeyFilesNotSwept, logging.EventToolKeyFilesNotSwept},
		"EventToolKeyFilesSweepFailed":      {hostworker.EventToolKeyFilesSweepFailed, logging.EventToolKeyFilesSweepFailed},
		"EventToolKeyFilesRemoved":          {hostworker.EventToolKeyFilesRemoved, logging.EventToolKeyFilesRemoved},
		"EventLoginSubstituted":             {hostworker.EventLoginSubstituted, logging.EventLoginSubstituted},
		"EventCLIFoldersNotSwept":           {hostworker.EventCLIFoldersNotSwept, logging.EventCLIFoldersNotSwept},
		"EventAttemptRootNotRemoved":        {hostworker.EventAttemptRootNotRemoved, logging.EventAttemptRootNotRemoved},
		"EventSessionRootsKept":             {hostworker.EventSessionRootsKept, logging.EventSessionRootsKept},
		"EventClaudeInvalidGrant":           {hostworker.EventClaudeInvalidGrant, logging.EventClaudeInvalidGrant},
		"EventClaudeRefreshRetry":           {hostworker.EventClaudeRefreshRetry, logging.EventClaudeRefreshRetry},
		"EventClaudeRefreshRejected":        {hostworker.EventClaudeRefreshRejected, logging.EventClaudeRefreshRejected},
		"EventClaudeCopyNotWritten":         {hostworker.EventClaudeCopyNotWritten, logging.EventClaudeCopyNotWritten},
		"EventClaudeSessionsRestart":        {hostworker.EventClaudeSessionsRestart, logging.EventClaudeSessionsRestart},
		"EventPrincipalCheckNotSent":        {hostworker.EventPrincipalCheckNotSent, logging.EventPrincipalCheckNotSent},
		"EventQuotaLoginVersionUnavailable": {hostworker.EventQuotaLoginVersionUnavailable, logging.EventQuotaLoginVersionUnavailable},
		"EventQuotaLoginFolderUnavailable":  {hostworker.EventQuotaLoginFolderUnavailable, logging.EventQuotaLoginFolderUnavailable},
	} {
		if pair[0] != pair[1] {
			t.Errorf("%s: use case %q, platform %q", name, pair[0], pair[1])
		}
	}
}

// turnLauncher is a root launcher that logs the turn of every `run` and the events around it.
func turnLauncher(t *testing.T) (iso *agentlauncher.Launcher, events string) {
	t.Helper()
	dir := t.TempDir()
	sudo, launcher, log := filepath.Join(dir, "sudo"), filepath.Join(dir, "launcher"), filepath.Join(dir, "events")
	if err := os.WriteFile(sudo, []byte("#!/bin/sh\nshift\nexec \"$@\"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	script := "#!/bin/sh\ncase \"$1\" in\nrun) echo \"run $3\" >> '" + log + "'; printf 'out\\n';;\nsignal) exit 0;;\ncomplete) echo \"complete $3\" >> '" + log + "'; exit 0;;\n*) exit 126;;\nesac\n"
	if err := os.WriteFile(launcher, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	return agentlauncher.New(agentlauncher.Config{Sudo: sudo, Launcher: launcher}), log
}

func events(t *testing.T, path string) []string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	return strings.Split(strings.TrimSpace(string(raw)), "\n")
}

// The model run of an attempt runs as the unit derived from it, and the journal hook fires
// after the command is built and before the launcher is asked to run it. A process without a
// turn id (a version probe, a quota probe) gets a random one and has no hook; a hook that
// fails means nothing was started.
func TestIsolatedRunUsesTheDerivedTurnAndCallsTheHookBeforeSpawning(t *testing.T) {
	derived := orch.LauncherTurn("attempt", 3)
	iso, log := turnLauncher(t)
	runner := processRunner{isolation: iso}

	var seenBeforeRun []string
	_, err := runner.Run(context.Background(), ports.Process{
		Argv: []string{"/bin/sh", "--version"}, LauncherTurn: derived,
		Assembled: func() error { seenBeforeRun = events(t, log); return nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(seenBeforeRun) != 0 {
		t.Fatalf("the hook ran after the launcher had started: %v", seenBeforeRun)
	}
	if got := events(t, log); !slices.Equal(got, []string{"run " + derived, "complete " + derived}) {
		t.Fatalf("launcher events %v; want the run and the completion of %s", got, derived)
	}

	other, otherLog := turnLauncher(t)
	if _, err := (processRunner{isolation: other}).Run(context.Background(), ports.Process{Argv: []string{"/bin/sh", "--version"}}); err != nil {
		t.Fatal(err)
	}
	got := events(t, otherLog)
	if len(got) != 2 || !regexp.MustCompile(`^run [0-9a-f]{32}$`).MatchString(got[0]) || strings.Contains(got[0], derived) {
		t.Fatalf("a process without a turn id must get a random one: %v", got)
	}

	refused, refusedLog := turnLauncher(t)
	_, err = (processRunner{isolation: refused}).Run(context.Background(), ports.Process{
		Argv: []string{"/bin/sh", "--version"}, LauncherTurn: derived,
		Assembled: func() error { return errors.New("journal unavailable") },
	})
	if !errors.Is(err, ports.ErrNotStarted) {
		t.Fatalf("a failed hook must be a proven no-send, got %v", err)
	}
	if got := events(t, refusedLog); len(got) != 0 {
		t.Fatalf("the launcher ran although the hook failed: %v", got)
	}
}
