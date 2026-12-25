package processenv_test

import (
	"os/exec"
	"reflect"
	"slices"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/platform/processenv"
)

func TestNormalizeKeepsLastAssignmentWithoutMutatingInput(t *testing.T) {
	t.Parallel()
	input := []string{"LANG=C", "HOME=/old", "LANG=C.UTF-8", "HOME=/new", "X=a=b", "X=", "BROKEN", "=invalid"}
	before := slices.Clone(input)
	want := []string{"LANG=C.UTF-8", "HOME=/new", "X=", "BROKEN", "=invalid"}
	if got := processenv.Normalize(input); !slices.Equal(got, want) || !slices.Equal(input, before) {
		t.Fatalf("normalization changed precedence or input: %q", got)
	}
	if processenv.Normalize(nil) != nil || processenv.Normalize([]string{}) == nil {
		t.Fatal("nil and explicit empty environments must stay distinct")
	}
}

func TestNormalizeMatchesExecLastWins(t *testing.T) {
	t.Parallel()
	input := []string{"LANG=C", "HOME=/old", "LANG=C.UTF-8", "HOME=/new", "VALUE=a=b"}
	var outputs [][]byte
	for _, env := range [][]string{input, processenv.Normalize(input)} {
		cmd := exec.CommandContext(t.Context(), "/bin/sh", "-c", `printf '%s\n' "$LANG" "$HOME" "$VALUE"`)
		cmd.Env = env
		out, err := cmd.Output()
		if err != nil {
			t.Fatal(err)
		}
		outputs = append(outputs, out)
	}
	if !reflect.DeepEqual(outputs[0], outputs[1]) || string(outputs[1]) != "C.UTF-8\n/new\na=b\n" {
		t.Fatalf("normal and normalized execution differ: %q", outputs)
	}
}
