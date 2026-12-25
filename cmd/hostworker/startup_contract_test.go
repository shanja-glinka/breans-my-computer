package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/agentlauncher"
)

// contractLauncher is a launcher whose login-store-contract verb answers line (or refuses with
// status 126 when line is empty): a stand-in for the root launcher of a given version.
func contractLauncher(t *testing.T, line string) *agentlauncher.Launcher {
	t.Helper()
	dir := t.TempDir()
	sudo := filepath.Join(dir, "sudo")
	body := "#!/bin/sh\n[ \"$3\" = login-store-contract ] || exit 2\n"
	if line == "" {
		body += "echo 'launch: unknown mode' >&2; exit 126\n"
	} else {
		body += "echo " + line + "\n"
	}
	if err := os.WriteFile(sudo, []byte(body), 0o700); err != nil {
		t.Fatal(err)
	}
	return agentlauncher.New(agentlauncher.Config{Sudo: sudo, Launcher: "/launch", Sessions: filepath.Join(dir, "s")})
}

// J3: an isolated shared host refuses to start next to a launcher that is not the v3 one
// (breans-login-store-v3), before the legacy sessions are stopped, a login is migrated or a hold
// is retried — whether or not a retired vault is present. An older launcher has no tombstones, so
// its "no record" is no proof.
func TestStartupRefusesALauncherWithoutTheLoginStoreV3Contract(t *testing.T) {
	t.Parallel()
	for name, line := range map[string]string{"v1 launcher": "breans-login-store-v1", "launcher without the verb": ""} {
		t.Run(name+" with a legacy vault", func(t *testing.T) {
			t.Parallel()
			stage, _, log := startupWith(t, &legacyRuntime{})
			stage.Verify = launcherVerifier(contractLauncher(t, line), true)
			if err := stage.run(context.Background()); err == nil {
				t.Fatal("the start must be refused")
			}
			if got := log.all(); len(got) != 0 {
				t.Fatalf("nothing may run before the contract is verified: %v", got)
			}
		})
		t.Run(name+" without a legacy vault", func(t *testing.T) {
			t.Parallel()
			var ran []string
			stage := startupStage{
				Verify:  launcherVerifier(contractLauncher(t, line), true),
				Retire:  func(context.Context) []string { ran = append(ran, "retire"); return nil },
				Release: func(context.Context) { ran = append(ran, "release") },
			}
			if err := stage.run(context.Background()); err == nil {
				t.Fatal("the start must be refused")
			}
			if len(ran) != 0 {
				t.Fatalf("nothing may run before the contract is verified: %v", ran)
			}
		})
	}
}

func TestStartupRunsEveryStepForTheV3Launcher(t *testing.T) {
	t.Parallel()
	var ran []string
	stage := startupStage{
		Verify:  launcherVerifier(contractLauncher(t, "breans-login-store-v3"), true),
		Retire:  func(context.Context) []string { ran = append(ran, "retire"); return nil },
		Release: func(context.Context) { ran = append(ran, "release") },
	}
	if err := stage.run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(ran, []string{"retire", "release"}) {
		t.Fatalf("steps %v", ran)
	}
}

// Finding 5: the sweep of the attempt and probe roots is the last step of the startup stage, so
// it ends before anything is admitted, and a refused start never reaches it.
func TestStartupSweepsTheRootsLastAndNeverAfterARefusedStart(t *testing.T) {
	t.Parallel()
	var ran []string
	stage := startupStage{
		Verify:  launcherVerifier(contractLauncher(t, "breans-login-store-v3"), true),
		Prove:   func(context.Context) error { ran = append(ran, "prove"); return nil },
		Release: func(context.Context) { ran = append(ran, "release") },
		Sweep:   func(context.Context) { ran = append(ran, "sweep") },
	}
	if err := stage.run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(ran, []string{"prove", "release", "sweep"}) {
		t.Fatalf("steps %v", ran)
	}
	ran = nil
	stage.Prove = func(context.Context) error { return errors.New("journal not listed") }
	if err := stage.run(context.Background()); err == nil || len(ran) != 0 {
		t.Fatalf("a refused proof must stop the stage before the sweep: %v %v", err, ran)
	}
}

// The check applies to an isolated host with login folders only.
func TestLauncherVerifierIsAbsentWithoutIsolationOrLoginFolders(t *testing.T) {
	t.Parallel()
	if launcherVerifier(nil, true) != nil {
		t.Fatal("a host without isolation has no launcher to verify")
	}
	if launcherVerifier(contractLauncher(t, "x"), false) != nil {
		t.Fatal("a host without login folders (a personal computer) is not verified")
	}
}
