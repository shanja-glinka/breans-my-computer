package meetingengine

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestProfileIsPrivateAndTakenByOne(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "profile")
	release, err := lockProfile(dir)
	if err != nil {
		t.Fatal(err)
	}
	if st, err := os.Stat(dir); err != nil || st.Mode().Perm() != 0o700 {
		t.Fatal(st, err)
	}
	if _, err := lockProfile(dir); !errors.Is(err, ErrProfileBusy) {
		t.Fatal("taken twice:", err)
	}
	if !errors.Is(refused(ReasonBusy), ErrProfileBusy) || errors.Is(refused(ReasonBlocked), ErrProfileBusy) {
		t.Error("a busy refusal")
	}
	release()
	release, err = lockProfile(dir)
	if err != nil {
		t.Fatal(err)
	}
	release()
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(dir, link); err != nil {
		t.Fatal(err)
	}
	if _, err := lockProfile(link); err == nil {
		t.Error("a link stands for the profile")
	}
	if _, err := lockProfile("relative"); err == nil {
		t.Error("a relative profile")
	}
}

func TestWindowNeedsADisplay(t *testing.T) {
	if _, err := graphicalSession([]string{"XDG_RUNTIME_DIR=/run/user/1000", "DISPLAY="}); !errors.Is(err, ErrNoDisplay) {
		t.Fatal(err)
	}
	got, err := graphicalSession([]string{"WAYLAND_DISPLAY=wayland-0", "SECRET_TOKEN=x", "XAUTHORITY=/home/u/.Xauthority"})
	if err != nil || !slices.Equal(got, []string{"WAYLAND_DISPLAY=wayland-0", "XAUTHORITY=/home/u/.Xauthority"}) {
		t.Fatal(got, err)
	}
}
