// Package claudesession is the host's client of a live Claude Code session (IMPL-083, phase 1b). One "claude -p" process with
// stream-json input and output serves one thread, so the launcher starts no process itself: [Launcher.Launch] opens the
// server, which holds the threads and a loopback MCP listener for their dynamic tools, and every StartThread or ResumeThread
// starts the process of its thread. The package implements [ports.AgentServerLauncher] and [ports.AgentServer] on top of
// [ports.SessionRunner]: the process runner owns the process group, the output bound and the isolation, and this package owns
// the protocol.
//
// The host is unattended. A dynamic tool call waits briefly for Claude to announce its tool-use ID in the active turn. The
// first binding survives process replacement. Client message IDs are fenced by the live process and by the session journal
// on resume. A CLI exit with unconfirmed inputs marks the turn lost. Resume verifies the journal's session ID before spawning
// the CLI. Model text, user inputs and the bearer token are excluded from diagnostics.
package claudesession
