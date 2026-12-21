// Package codexcli implements [ports.CLIExecutor] with the pinned Codex CLI
// in non-interactive mode: `codex exec --json` (JSONL events) and
// `codex exec resume <id>`. Flags are taken only from the installed CLI's
// --help output; the capability matrix is CAPABILITIES.md. The CLI runs in a
// read-only sandbox with an explicit environment; user prompts go through
// stdin and application instructions through a private model_instructions_file,
// never argv text, and the global --last is never used (spec 02 §10).
package codexcli
