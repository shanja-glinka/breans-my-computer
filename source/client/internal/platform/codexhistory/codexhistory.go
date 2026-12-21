// Package codexhistory pins the Codex setting that keeps a prompt out of the CLI's history file.
//
// Codex appends every prompt to history.jsonl at the top of CODEX_HOME. On a shared host that
// folder is the principal's one login folder, common to every turn and session of the principal,
// so a prompt written there would be readable by other sessions and by thread turns (D-87).
// Every Codex process this worker starts (a turn, an interactive session, the quota probe)
// carries Setting as its last override, after anything a caller supplies, so the product wins.
package codexhistory

// Setting is the `-c` override that turns the history file off (config key history.persistence,
// present in the Codex 0.161.0 configuration schema; the 0.168.0 and 0.169.0
// schemas were not checked for this key).
const Setting = `history.persistence="none"`
