package main

import (
	"fmt"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"testing"
)

// TestLeadShimGroupLeadsOnlyWhenStartedByTheShim runs each case in a child process: the leader change must not touch
// the test binary's own group.
func TestLeadShimGroupLeadsOnlyWhenStartedByTheShim(t *testing.T) {
	switch os.Getenv("HOSTWORKER_TEST_LEAD") {
	case "shim":
		if err := leadShimGroup(); err != nil {
			fmt.Fprintln(os.Stderr, "lead:", err)
			os.Exit(3)
		}
		if syscall.Getpgrp() != os.Getpid() {
			fmt.Fprintln(os.Stderr, "the worker is not the leader of its group")
			os.Exit(4)
		}
		if os.Getenv(shimEnv) != "" {
			fmt.Fprintln(os.Stderr, "the shim variable reached the worker's own environment")
			os.Exit(5)
		}
		if !startedByShim {
			fmt.Fprintln(os.Stderr, "the worker does not know that the shim started it")
			os.Exit(6)
		}
		os.Exit(0)
	case "by-hand":
		if err := leadShimGroup(); err != nil {
			fmt.Fprintln(os.Stderr, "lead:", err)
			os.Exit(3)
		}
		if syscall.Getpgrp() == os.Getpid() {
			fmt.Fprintln(os.Stderr, "a worker started by hand changed its group")
			os.Exit(4)
		}
		if startedByShim {
			fmt.Fprintln(os.Stderr, "a worker started by hand takes a restart for granted")
			os.Exit(6)
		}
		os.Exit(0)
	}
	for _, tc := range []struct {
		mode string
		env  string
	}{
		{mode: "shim", env: shimEnv + "=1"},
		{mode: "by-hand", env: shimEnv + "="},
	} {
		t.Run(tc.mode, func(t *testing.T) {
			cmd := exec.Command(os.Args[0], "-test.run=^TestLeadShimGroupLeadsOnlyWhenStartedByTheShim$")
			cmd.Env = append(os.Environ(), "HOSTWORKER_TEST_LEAD="+tc.mode, tc.env)
			out, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("child: %v\n%s", err, strings.TrimSpace(string(out)))
			}
		})
	}
}
