package logging

import "log/slog"

// EventKey is the attribute naming what a record reports. Every record
// carries it: a record logged without one gets [EventLog].
const EventKey = "event"

// Stable event names (snake_case) the log pipeline, dashboards and alerts
// select on (docs/convetions/backend/OBSERVABILITY.md). Renaming one breaks
// their queries.
const (
	// EventLog marks a record that names no event of its own.
	EventLog = "log"
	// EventServiceStarted is written once when a process has its telemetry.
	EventServiceStarted = "service_started"
	// EventHTTPRequest is a sampled or debug record of a fast HTTP request.
	EventHTTPRequest = "http_request"
	// EventHTTPRequestSlow is an HTTP request at least LOG_SLOW_REQUEST long.
	EventHTTPRequestSlow = "http_request_slow"
	// EventHTTPRequestFailed is an HTTP request answered with 5xx.
	EventHTTPRequestFailed = "http_request_failed"
	// EventGraphQLOperationResult is the edge record of every browser
	// GraphQL operation, the single incident boundary.
	EventGraphQLOperationResult = "graphql_operation_result"
	// EventGraphQLRequest is an owner operation that returned errors or was
	// sampled.
	EventGraphQLRequest = "graphql_request"
	// EventGraphQLRequestSlow is an owner operation at least
	// LOG_SLOW_GRAPHQL long.
	EventGraphQLRequestSlow = "graphql_request_slow"
	// EventGraphQLResolverPanic is a recovered resolver panic of an owner.
	EventGraphQLResolverPanic = "graphql_resolver_panic"
	// EventDBQuerySlow is a SQL query at least LOG_SLOW_SQL long.
	EventDBQuerySlow = "db_query_slow"
	// EventDBQueryFailed is a SQL query that failed (no rows and
	// cancellation are not failures).
	EventDBQueryFailed = "db_query_failed"
	// EventTurnStage marks one stage of an agent turn on the way from a person's message to the agent's answer (IMPL-083 phase 0):
	// fields surface, route, stage, task_id or job_id, since_accept_ms and the traceId of the person's request.
	EventTurnStage = "turn_stage"
	// EventStageBudgetExceeded marks a measured step of a Work publication that exceeded its budget (IMPL-083 phase 5 §9).
	EventStageBudgetExceeded = "stage_budget_exceeded"
	// EventRateLimited reports refusals of an edge rate limit policy.
	EventRateLimited = "rate_limited"
	// EventLogRecordsDropped reports log records lost to a stalled output.
	EventLogRecordsDropped = "log_records_dropped"
	// EventTurnProofsNotListed reports that the host journal could not list the turns it may prove.
	EventTurnProofsNotListed = "turn_proofs_not_listed"
	// EventTurnEndUnproven reports a turn whose unit the launcher did not prove stopped.
	EventTurnEndUnproven = "turn_end_unproven"
	// EventTurnProofStoreFull reports that the launcher's absence mark store is full, so no
	// turn can be proven until it reboots.
	EventTurnProofStoreFull = "turn_proof_store_full"
	// EventTurnEndProven reports a turn whose process is proven gone.
	EventTurnEndProven = "turn_end_proven"
	// EventTurnGoneNotRecorded reports a proven turn whose process_gone receipt was not journaled.
	EventTurnGoneNotRecorded = "turn_gone_not_recorded"
	// EventToolKeyFilesNotSwept reports that the leftover sweep of product-tool key files found
	// the runtime in an unknown state and will be retried.
	EventToolKeyFilesNotSwept = "tool_key_files_not_swept"
	// EventToolKeyFilesSweepFailed reports key files or token payloads that could not be read or
	// removed during the leftover sweep.
	EventToolKeyFilesSweepFailed = "tool_key_files_sweep_failed"
	// EventToolKeyFilesRemoved reports key files of sessions without a live pane that were removed.
	EventToolKeyFilesRemoved = "tool_key_files_removed"
	// EventLoginSubstituted reports that the shared Codex login file of a principal changed to a
	// different account than the one activated; the principal reads «no login» until an admin
	// logs in again (IMPL-059 B2b N11).
	EventLoginSubstituted = "login_substituted"
	// EventCLIFoldersNotSwept reports that leftover attempt or probe roots were kept at start: the
	// stop of their turn is not proven, or the launcher refused to remove them.
	EventCLIFoldersNotSwept = "cli_folders_not_swept"
	// EventAttemptRootNotRemoved reports that the attempt root of a finished turn, whose end was
	// proven, could not be removed through the launcher; the startup sweep tries again.
	EventAttemptRootNotRemoved = "attempt_root_not_removed"
	// EventSessionRootsKept reports that product-read roots or restored native copies were kept at
	// start: the stop of their turn is not proven (or the journal could not list the unproven
	// turns), or the host could not remove them.
	EventSessionRootsKept = "session_roots_kept"
	// EventClaudeInvalidGrant reports that the provider refused the refresh token of a host-held
	// Claude login: the principal has no login until an admin signs in again (IMPL-059 B2b-2).
	EventClaudeInvalidGrant = "claude_invalid_grant"
	// EventClaudeRefreshRetry reports a Claude token refresh that did not complete (timeout,
	// transport error, 5xx): it is retried with a pause.
	EventClaudeRefreshRetry = "claude_refresh_retry"
	// EventClaudeRefreshRejected reports a Claude token refresh answered with something other than
	// a success or an invalid_grant; it is retried.
	EventClaudeRefreshRejected = "claude_refresh_rejected"
	// EventClaudeCopyNotWritten reports a session copy of the Claude login that the launcher's
	// credential-sync could not write; the next tick tries again.
	EventClaudeCopyNotWritten = "claude_copy_not_written"
	// EventClaudeSessionsRestart reports that a new Claude login was activated while work sessions
	// run on the old one: they keep running and are marked for a restart.
	EventClaudeSessionsRestart = "claude_sessions_restart"
	// EventSharedWorkerAccess reports one administrator action on the SSH access of a shared worker
	// (IMPL-059 B6c-1); app/orchestrator writes the same value, an app package cannot import this one.
	EventSharedWorkerAccess = "shared_worker_access"
	// EventWorkerJob reports the preparation jobs of a shared worker's machine (IMPL-059 B6c-2a):
	// an administrator starting or cancelling one, the runner taking a step, the end of the job, the
	// registration of the worker after the start, and the refusal to plan the bundle. app/orchestrator
	// writes the same value, an app package cannot import this one.
	EventWorkerJob = "worker_job"
	// EventWorkerTransfer reports an administrator's start or cancel of a transfer of data between two
	// shared workers (IMPL-059 B5b-1a): one line per outcome, with the ids of both workers and the safe
	// outcome. app/orchestrator writes the same value, an app package cannot import this one.
	EventWorkerTransfer = "worker_transfer"
	// EventTransferStaging reports, once at start, that the Orchestrator's archive staging of worker transfers is
	// ready (IMPL-059 B5b-1b) and how many staged files the start sweep removed. It has no other outcome.
	EventTransferStaging = "transfer_staging"
	// EventSharedWorkerAccessUnavailable reports at start that the Orchestrator cannot offer a part of
	// the SSH access of shared workers (IMPL-059 B6c): there is no secrets key, or no release to build a
	// worker bundle from. The process still starts and answers the affected actions with a safe code.
	EventSharedWorkerAccessUnavailable = "shared_worker_access_unavailable"
	// EventPrincipalCheckSkipped reports a login and limit check that a host reported and the
	// Orchestrator did not take (IMPL-059 B12): the principal is not the host's own, the check is
	// from the future, too old or malformed. app/orchestrator writes the same value, an app
	// package cannot import this one.
	EventPrincipalCheckSkipped = "principal_check_skipped"
	// EventPrincipalCheckNotSent reports that a host could not deliver its principal checks to the
	// Orchestrator (IMPL-059 B12); the next scheduled round tries again.
	EventPrincipalCheckNotSent = "principal_check_not_sent"
	// EventQuotaLoginVersionUnavailable reports that the login version of a principal could not be
	// read when its check was made (IMPL-059 B12); the check reports an error and the next round
	// tries again. app/hostworker writes the same value, an app package cannot import this one.
	EventQuotaLoginVersionUnavailable = "quota_login_version_unavailable"
	// EventQuotaLoginFolderUnavailable reports that the host-held Claude login of a principal could
	// not be read when its check was made (IMPL-059 B12); the check reports an error and the next
	// round tries again. app/hostworker writes the same value.
	EventQuotaLoginFolderUnavailable = "quota_login_folder_unavailable"
)

// Event returns the attribute naming the event of a record.
func Event(name string) slog.Attr {
	return slog.String(EventKey, name)
}
