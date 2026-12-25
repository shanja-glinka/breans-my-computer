// Package claudecli implements [ports.CLIExecutor] with the pinned Claude
// Code CLI in print mode: `claude -p --output-format stream-json --verbose`.
// Flags are taken only from the installed CLI's --help output; the
// capability matrix is CAPABILITIES.md. Built-in tools are disabled with
// --tools "" and MCP with --strict-mcp-config; prompts go through stdin and
// a system prompt file, never argv.
package claudecli
