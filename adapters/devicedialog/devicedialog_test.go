package devicedialog

import (
	"context"
	"errors"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"testing"
)

// TestTheScriptCompiles: a window that cannot be built would silently leave every Mac with the command in the terminal alone.
func TestTheScriptCompiles(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("osacompile exists on macOS only")
	}
	out, err := exec.CommandContext(t.Context(), "osacompile", "-e", script, "-o", filepath.Join(t.TempDir(), "dialog.scpt")).CombinedOutput()
	if err != nil {
		t.Fatalf("%v: %s", err, out)
	}
}

// TestOnlyTheAllowButtonAllows: a closed window, a failure and any other answer allow nothing, and the name never becomes a part of the program.
func TestOnlyTheAllowButtonAllows(t *testing.T) {
	const name = `" & (do shell script "id") & "`
	for answer, want := range map[string]bool{"allow\n": true, "refuse\n": false, "": false} {
		d := NewWith("darwin", func(_ context.Context, _ string, args ...string) (string, error) {
			if !slices.Equal(args, []string{"-e", script, "--", name, "K7QF-2M9X"}) {
				t.Fatalf("the arguments are %q", args)
			}
			return answer, nil
		})
		if got, err := d.Ask(t.Context(), name, "K7QF-2M9X"); err != nil || got != want {
			t.Errorf("%q: %v %v", answer, got, err)
		}
	}
	d := NewWith("darwin", func(context.Context, string, ...string) (string, error) { return "allow", errors.New("closed") })
	if got, err := d.Ask(t.Context(), name, "K7QF-2M9X"); got || !errors.Is(err, ErrUnavailable) {
		t.Fatalf("a failed window: %v %v", got, err)
	}
}
