// Package codexappserver is the host's client of `codex app-server`, the long-lived JSON-RPC server of the Codex CLI
// (IMPL-083). One process serves many threads over stdio, one JSON object per line. The package implements
// [ports.AgentServerLauncher] and [ports.AgentServer] on top of [ports.SessionRunner]: the process runner owns the process
// group, the output bound and the isolation, and this package owns the protocol.
//
// The host is unattended. Every server request gets an answer: a decline, a denial or a JSON-RPC error, never silence.
// Texts the model wrote and the inputs of users never reach a log; only ids, methods and statuses may.
package codexappserver
