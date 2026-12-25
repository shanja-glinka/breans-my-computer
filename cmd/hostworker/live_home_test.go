//go:build livecodex || liveclaude

package main

import "os"

// ownerHome is the home directory the test run started with. The live tests need it for the owner's provider sign-in;
// every other test runs with HOME at a temporary directory (TestMain), so only these build-tagged tests read it.
var ownerHome = os.Getenv("HOME")
