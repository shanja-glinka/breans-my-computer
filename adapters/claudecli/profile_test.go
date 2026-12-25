package claudecli

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"

	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
)

func TestPersonalProfileArgvLoadsNoSettingSourcesAndNoHooks(t *testing.T) {
	t.Parallel()
	turn := ports.Turn{Mode: ports.TurnStart, Tools: "none", ProfileRequired: true, NativeSettingsFile: "/w/.breans-profile.json"}
	args := Args(turn, "", false)
	if !slices.Contains(args, "--tools") || args[slices.Index(args, "--tools")+1] != "" {
		t.Fatalf("profile argv lost --tools \"\": %v", args)
	}
	i := slices.Index(args, "--setting-sources")
	if i < 0 || args[i+1] != "" || args[i+2] != "--settings" || args[i+3] != "/w/.breans-profile.json" {
		t.Fatalf("profile argv %v lacks --setting-sources \"\" --settings <profile>", args)
	}
}

func TestOwnNonCatalogueTurnWithoutTheProfileKeepsItsSettings(t *testing.T) {
	t.Parallel()
	args := Args(ports.Turn{Mode: ports.TurnStart, Tools: "none"}, "", false)
	if slices.Contains(args, "--settings") || slices.Contains(args, "--setting-sources") {
		t.Fatalf("plain turn changed its setting sources: %v", args)
	}
}

func TestPrepareProfileWritesDisabledHooksAndCleansUp(t *testing.T) {
	t.Parallel()
	turn := ports.Turn{Workdir: t.TempDir(), ProfileRequired: true}
	cleanup, err := prepareProfile(t.Context(), &turn, managedFixture(t))
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(turn.Workdir, ".breans-profile.json"); turn.NativeSettingsFile != want {
		t.Fatalf("settings file %q, want %q", turn.NativeSettingsFile, want)
	}
	raw, err := os.ReadFile(turn.NativeSettingsFile)
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	if err := json.Unmarshal(raw, &got); err != nil || got["disableAllHooks"] != true || len(got) != 1 {
		t.Fatalf("profile file %s (%v), want only disableAllHooks true", raw, err)
	}
	cleanup()
	if _, err := os.Stat(turn.NativeSettingsFile); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("profile file survives its turn: %v", err)
	}
}

func TestCrossPersonResumeWithoutCatalogueIsRefusedBeforeAnySpawn(t *testing.T) {
	t.Parallel()
	turn := ports.Turn{Mode: ports.TurnResume, NativeHandle: "session-1", ProfileRequired: true, CrossPerson: true}
	// The executor has no runner: a refused turn returns before Resolve, so nothing is started.
	_, err := New(Config{}).Run(context.Background(), turn, nil)
	if !errors.Is(err, ports.ErrNotStarted) {
		t.Fatalf("cross-person resume error %v, want ErrNotStarted", err)
	}
}
