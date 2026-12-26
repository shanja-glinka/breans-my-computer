package main

import (
	"os"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/projectkit"
)

// TestMain lets the program of the tests be the one the guard of a project starts inside (projectInside): the kit starts the running
// program again, and without this it would run every test once more.
func TestMain(m *testing.M) {
	if len(os.Args) > 2 && os.Args[1] == "project" && os.Args[2] == projectInside {
		os.Exit(projectkit.Inside(os.Args[3:], os.Stderr))
	}
	os.Exit(m.Run())
}
