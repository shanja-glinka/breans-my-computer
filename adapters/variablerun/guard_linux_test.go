package variablerun

import (
	"os"
	"os/exec"
	"slices"
	"strings"
	"syscall"
	"testing"
)

func TestVariableLinuxRules(t *testing.T) {
	t.Setenv("SAMPLE", canary)
	for _, policy := range []struct {
		anyAddress bool
		proxy      string
	}{{false, ""}, {false, proxyAddress}, {true, ""}} {
		cmd := guard(t.Context(), "/helper", "/root", policy.proxy, policy.anyAddress)
		if !slices.Contains(cmd.Args, "--unshare-all") || !slices.Contains(cmd.Args, "--as-pid-1") || slices.Contains(cmd.Args, "--share-net") != policy.anyAddress || slices.Contains(cmd.Args, proxySocket) != (policy.proxy != "") || slices.Contains(cmd.Args, "--bind") || !slices.Contains(cmd.Args, sourceFolder) || strings.Contains(strings.Join(cmd.Args, " ")+strings.Join(cmd.Env, " "), canary) {
			t.Fatal("unsafe namespace")
		}
	}
}

// Set both limits only in a child: lowering the hard limit cannot be undone.
func TestVariableLinuxCoreLimit(t *testing.T) {
	if os.Getenv("BREANS_TEST_CORE_LIMIT") == "child" {
		// The host and the isolated child may both install the same limit.
		for attempt := range 2 {
			var limit syscall.Rlimit
			if !preventCoreDump() || syscall.Getrlimit(syscall.RLIMIT_CORE, &limit) != nil || limit.Cur != 1 || limit.Max != 1 {
				t.Fatalf("core dump limit was not installed on attempt %d", attempt+1)
			}
		}
		return
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), exe, "-test.run=^TestVariableLinuxCoreLimit$")
	cmd.Env = []string{"BREANS_TEST_CORE_LIMIT=child"}
	if err := cmd.Run(); err != nil {
		t.Fatal(err)
	}
}
