package hostworker

import "log/slog"

// The log event names of the host worker's use cases (docs/observability/conventions/logging.md).
// The canonical constants live in platform/logging/events.go, but a use case may not import
// platform (depguard "app"), so the names are repeated here and a test in cmd/hostworker pins
// each of them, and EventKey, to the platform constant of the same name.
const (
	// EventKey is the attribute naming what a record reports (logging.EventKey).
	EventKey = "event"
	// EventTurnProofsNotListed mirrors logging.EventTurnProofsNotListed.
	EventTurnProofsNotListed = "turn_proofs_not_listed"
	// EventTurnEndUnproven mirrors logging.EventTurnEndUnproven.
	EventTurnEndUnproven = "turn_end_unproven"
	// EventTurnProofStoreFull mirrors logging.EventTurnProofStoreFull.
	EventTurnProofStoreFull = "turn_proof_store_full"
	// EventTurnEndProven mirrors logging.EventTurnEndProven.
	EventTurnEndProven = "turn_end_proven"
	// EventTurnGoneNotRecorded mirrors logging.EventTurnGoneNotRecorded.
	EventTurnGoneNotRecorded = "turn_gone_not_recorded"
	// EventToolKeyFilesNotSwept mirrors logging.EventToolKeyFilesNotSwept.
	EventToolKeyFilesNotSwept = "tool_key_files_not_swept"
	// EventToolKeyFilesSweepFailed mirrors logging.EventToolKeyFilesSweepFailed.
	EventToolKeyFilesSweepFailed = "tool_key_files_sweep_failed"
	// EventToolKeyFilesRemoved mirrors logging.EventToolKeyFilesRemoved.
	EventToolKeyFilesRemoved = "tool_key_files_removed"
	// EventLoginSubstituted mirrors logging.EventLoginSubstituted.
	EventLoginSubstituted = "login_substituted"
	// EventCLIFoldersNotSwept mirrors logging.EventCLIFoldersNotSwept.
	EventCLIFoldersNotSwept = "cli_folders_not_swept"
	// EventAttemptRootNotRemoved mirrors logging.EventAttemptRootNotRemoved.
	EventAttemptRootNotRemoved = "attempt_root_not_removed"
	// EventSessionRootsKept mirrors logging.EventSessionRootsKept.
	EventSessionRootsKept = "session_roots_kept"
	// EventClaudeInvalidGrant mirrors logging.EventClaudeInvalidGrant.
	EventClaudeInvalidGrant = "claude_invalid_grant"
	// EventClaudeRefreshRetry mirrors logging.EventClaudeRefreshRetry.
	EventClaudeRefreshRetry = "claude_refresh_retry"
	// EventClaudeRefreshRejected mirrors logging.EventClaudeRefreshRejected.
	EventClaudeRefreshRejected = "claude_refresh_rejected"
	// EventClaudeCopyNotWritten mirrors logging.EventClaudeCopyNotWritten.
	EventClaudeCopyNotWritten = "claude_copy_not_written"
	// EventClaudeSessionsRestart mirrors logging.EventClaudeSessionsRestart.
	EventClaudeSessionsRestart = "claude_sessions_restart"
	// EventPrincipalCheckNotSent mirrors logging.EventPrincipalCheckNotSent.
	EventPrincipalCheckNotSent = "principal_check_not_sent"
	// EventQuotaLoginVersionUnavailable mirrors logging.EventQuotaLoginVersionUnavailable.
	EventQuotaLoginVersionUnavailable = "quota_login_version_unavailable"
	// EventQuotaLoginFolderUnavailable mirrors logging.EventQuotaLoginFolderUnavailable.
	EventQuotaLoginFolderUnavailable = "quota_login_folder_unavailable"
)

// event returns the attribute naming the event of a record.
func event(name string) slog.Attr { return slog.String(EventKey, name) }
