package codexcli

import (
	"context"
	"errors"
	"slices"
	"testing"

	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
)

// profileTurn is a fresh non-catalogue turn of a personal machine (D-92 item 8).
func profileTurn(profileRequired bool) ports.Turn {
	return ports.Turn{Mode: ports.TurnStart, Tools: "none", ProfileRequired: profileRequired, Workdir: "/w", Home: "/h", Model: "m"}
}

func TestPersonalProfileReplacesTheReadOnlySandboxOfAFreshTurn(t *testing.T) {
	t.Parallel()
	args := Args(profileTurn(true), "", nil)
	for _, want := range []string{
		"features.shell_tool=false", "features.unified_exec=false", "features.view_image=false",
		`default_permissions="personal"`, "permissions.personal.network.enabled=false",
	} {
		if !slices.Contains(args, want) {
			t.Fatalf("profile argv lacks %s: %v", want, args)
		}
	}
	if slices.Contains(args, "-s") || slices.ContainsFunc(args, func(a string) bool { return a == `sandbox_mode="read-only"` }) {
		t.Fatalf("profile argv keeps the read-only sandbox: %v", args)
	}
	if n := len(args); n < 3 || !slices.Equal(args[n-3:], []string{"-C", "/w", "-"}) {
		t.Fatalf("profile argv tail %v, want -C /w -", args)
	}
}

func TestOwnNonCatalogueTurnWithoutTheProfileKeepsTheReadOnlySandbox(t *testing.T) {
	t.Parallel()
	args := Args(profileTurn(false), "", nil)
	if !slices.Contains(args, "-s") || !slices.Contains(args, "read-only") {
		t.Fatalf("plain turn lost its read-only sandbox: %v", args)
	}
	if slices.ContainsFunc(args, func(a string) bool { return a == `default_permissions="personal"` }) {
		t.Fatalf("plain turn carries the personal profile: %v", args)
	}
}

func TestPersonalProfileResumeDropsSandboxModeOnlyWhenProfiled(t *testing.T) {
	t.Parallel()
	turn := profileTurn(true)
	turn.Mode, turn.NativeHandle = ports.TurnResume, "thread-1"
	args := Args(turn, "", nil)
	if slices.ContainsFunc(args, func(a string) bool { return a == `sandbox_mode="read-only"` }) {
		t.Fatalf("profiled resume keeps sandbox_mode: %v", args)
	}
	if !slices.Contains(args, `default_permissions="personal"`) || !slices.Equal(args[len(args)-2:], []string{"thread-1", "-"}) {
		t.Fatalf("profiled resume argv %v", args)
	}
	turn.ProfileRequired = false
	if plain := Args(turn, "", nil); !slices.Contains(plain, `sandbox_mode="read-only"`) {
		t.Fatalf("plain resume lost sandbox_mode: %v", plain)
	}
}

func TestCatalogueTurnKeepsItsOwnProfileWhenProfileRequired(t *testing.T) {
	t.Parallel()
	turn := profileTurn(true)
	turn.Tools, turn.MCPAddress, turn.MCPToken = "product-read-v1", "http://127.0.0.1:1", "token"
	if slices.ContainsFunc(Args(turn, "", nil), func(a string) bool { return a == `default_permissions="personal"` }) {
		t.Fatal("a catalogue turn took the personal profile over its product profile")
	}
	if !profile(profileTurn(true)) || profile(turn) || profile(profileTurn(false)) {
		t.Fatal("profile() must select only profile-required non-catalogue turns")
	}
}

func TestCrossPersonResumeWithoutCatalogueIsRefusedBeforeAnySpawn(t *testing.T) {
	t.Parallel()
	turn := profileTurn(true)
	turn.CrossPerson, turn.Mode, turn.NativeHandle = true, ports.TurnResume, "thread-1"
	// The executor has no runner: a refused turn returns before Resolve, so nothing is started.
	_, err := New(Config{}).Run(context.Background(), turn, nil)
	if !errors.Is(err, ports.ErrNotStarted) {
		t.Fatalf("cross-person resume error %v, want ErrNotStarted", err)
	}
}
