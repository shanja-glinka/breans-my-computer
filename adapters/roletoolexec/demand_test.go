package roletoolexec

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestDemandOnlyAllowsLiteralOperationsAndNoAmbientSecrets(t *testing.T) {
	self := filepath.Join(t.TempDir(), SelfProgram)
	if err := os.WriteFile(self, []byte("synthetic"), 0o700); err != nil {
		t.Fatal(err)
	}
	self, err := filepath.EvalSymlinks(self)
	if err != nil {
		t.Fatal(err)
	}
	defer func(old func() (string, error)) { selfExecutable = old }(selfExecutable)
	selfExecutable = func() (string, error) { return self, nil }
	for _, op := range []string{"top", "trend", "regions"} {
		if got, builtin, err := programOf([]string{SelfProgram, "demand", op}); err != nil || !builtin || got != self {
			t.Fatalf("%s: %s %v", op, got, err)
		}
	}
	for _, argv := range [][]string{{SelfProgram, "demand"}, {SelfProgram, "demand", "setup"}, {SelfProgram, "demand", "run"}} {
		if _, _, err := programOf(argv); !errors.Is(err, ErrSelfCommand) {
			t.Errorf("accepted %q", argv)
		}
	}
	for _, template := range [][]string{{SelfProgram, "{op}", "top"}, {SelfProgram, "demand", "{op}"}, {SelfProgram, "{unused}", "demand", "regions"}} {
		val := "demand"
		if template[1] == "demand" {
			val = "top"
		}
		if _, err := Argv(template, []Argument{{Name: "op"}, {Name: "unused"}}, map[string]string{"op": val}); !errors.Is(err, ErrSelfCommand) {
			t.Errorf("accepted dynamic prefix %q", template)
		}
	}
	env := []string{"YANDEX_SEARCH_API_KEY=synthetic", "YANDEX_FOLDER_ID=folder", "WORKCORE_DEMAND_GUARD=synthetic"}
	if len(environ(env, env, true)) != 0 || len(environ(env, env, false)) != 0 {
		t.Fatal("ordinary calls inherited registry values")
	}
}
