package main

import (
	"bytes"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestSplitActionReadsTheFlagInBothForms(t *testing.T) {
	action, rest, ok := splitAction([]string{"-action", "update", "-home", "/x"})
	if !ok || action != "update" || !reflect.DeepEqual(rest, []string{"-home", "/x"}) {
		t.Fatalf("separate form: %q %v %v", action, rest, ok)
	}
	action, rest, ok = splitAction([]string{"-home", "/x", "--action=verify-install", "-feed", "/f"})
	if !ok || action != "verify-install" || !reflect.DeepEqual(rest, []string{"-home", "/x", "-feed", "/f"}) {
		t.Fatalf("equals form: %q %v %v", action, rest, ok)
	}
	if _, _, ok := splitAction([]string{}); ok {
		t.Fatal("no arguments named an action")
	}
	if _, _, ok := splitAction([]string{"-action"}); ok {
		t.Fatal("a dangling -action named an action")
	}
}

func TestPersonalActionsWriteTheirStateAndRefuseBadInput(t *testing.T) {
	home := t.TempDir()
	var out, errOut bytes.Buffer

	// There is no switch of the background check: the action is unknown and writes nothing (IMPL-084, D-191).
	if code := runPersonalAction("autoupdate", []string{"-home", home, "-value", "off"}, &out, &errOut); code != 2 {
		t.Fatalf("autoupdate is not an action: exit %d, want 2", code)
	}
	if _, err := os.Stat(filepath.Join(home, "state", "autoupdate")); !os.IsNotExist(err) {
		t.Fatalf("state/autoupdate was written: %v", err)
	}

	out.Reset()
	errOut.Reset()
	if code := runPersonalAction("origin", []string{"-home", home, "-value", "http://threads.example"}, &out, &errOut); code != 1 {
		t.Fatalf("a plain http origin: exit %d, want 1", code)
	}
	if code := runPersonalAction("origin", []string{"-home", home, "-value", "https://threads.example"}, &out, &errOut); code != 0 {
		t.Fatalf("an https origin: exit %d: %s", code, errOut.String())
	}
	if code := runPersonalAction("verify-install", []string{"-home", home}, &out, &errOut); code != 2 {
		t.Fatalf("verify-install without a feed: exit %d, want 2", code)
	}
	if code := runPersonalAction("verify-install", []string{"-home", home, "-feed", home, "-origin", "http://threads.example"}, &out, &errOut); code != 1 {
		t.Fatalf("verify-install with an origin that is not a feed address: exit %d, want 1", code)
	}
	if code := runPersonalAction("unknown", []string{"-home", home}, &out, &errOut); code != 2 {
		t.Fatalf("an unknown action: exit %d, want 2", code)
	}
}

func TestBuiltinKeysAreEmptyWithoutABuildKey(t *testing.T) {
	keys, err := builtinKeys()
	if err != nil || len(keys) != 0 {
		t.Fatalf("builtinKeys without a build value = %v, %v; want an empty set", keys, err)
	}
}
