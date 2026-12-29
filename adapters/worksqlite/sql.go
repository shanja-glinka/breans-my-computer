package worksqlite

// SQL statements of the store. Every value is a bound parameter, and the statements
// are the only SQL text of the adapter.
const (
	userVersionSQL = `PRAGMA user_version`

	selectReceiptSQL = `SELECT fingerprint, applied, refusal, first_seq, last_seq, at
FROM receipts WHERE work_id = ? AND command_id = ?`
	insertReceiptSQL = `INSERT INTO receipts (work_id, command_id, fingerprint, applied, refusal, first_seq, last_seq, at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?)`
	selectSkillSessionSQL = `SELECT session FROM participant_skill_sessions WHERE work_id = ? AND execution_request_id = ?`
	upsertSkillSessionSQL = `INSERT INTO participant_skill_sessions (work_id, execution_request_id, session) VALUES (?, ?, ?)
ON CONFLICT (work_id, execution_request_id) DO UPDATE SET session = excluded.session`
	selectSkillSessionsSQL = `SELECT p.execution_request_id, a.participant_id, a.outcome, p.session
FROM participant_skill_sessions AS p JOIN attempts AS a
ON a.work_id = p.work_id AND a.execution_request_id = p.execution_request_id
WHERE p.work_id = ? AND a.participant_id = (SELECT participant_id FROM attempts WHERE work_id = ? AND execution_request_id = ?) ORDER BY a.position`

	selectExactSkillReceiptsSQL = `SELECT p.execution_request_id, a.participant_id, a.outcome, json_extract(c.value, '$.response')
FROM participant_skill_sessions AS p JOIN attempts AS a ON a.work_id=p.work_id AND a.execution_request_id=p.execution_request_id,
json_each(p.session, '$.calls') AS c
WHERE p.work_id=? AND a.participant_id=(SELECT participant_id FROM attempts WHERE work_id=? AND execution_request_id=?)
AND json_extract(c.value, '$.request_id')=? AND (?='' OR json_extract(c.value, '$.response.receipt_id')=?)
ORDER BY a.position DESC LIMIT 17`

	selectWorkSQL = `SELECT id, owner_id, representative_id, config_revision,
max_parallel_per_participant, max_attempts, max_review_rounds, next_seq,
inbox_turns_per_hour, reconsider_min_ms, reconsider_max_ms, continues_per_item,
provider_deferral_ms, cooperator_turns_per_hour, no_progress_turns, ambient_turns_per_hour, answer_window_ms, claim_wait_ms, coop, files_out, resources, decisions, handoff, engineer, task_session, exchange, session_policy,
session_budget_tokens, session_pressure_percent, session_participants, session_revision, stopped_seq, local_only, local_cooperator_id
FROM works WHERE id = ?`
	insertWorkSQL = `INSERT INTO works (id, owner_id, representative_id, config_revision,
max_parallel_per_participant, max_attempts, max_review_rounds, next_seq,
inbox_turns_per_hour, reconsider_min_ms, reconsider_max_ms, continues_per_item,
provider_deferral_ms, cooperator_turns_per_hour, no_progress_turns, ambient_turns_per_hour, answer_window_ms, claim_wait_ms,
session_budget_tokens, session_pressure_percent, session_participants, local_only, local_cooperator_id)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`
	updateWorkSQL = `UPDATE works SET owner_id = ?, representative_id = ?, config_revision = ?,
max_parallel_per_participant = ?, max_attempts = ?, max_review_rounds = ?, next_seq = ?,
inbox_turns_per_hour = ?, reconsider_min_ms = ?, reconsider_max_ms = ?, continues_per_item = ?,
provider_deferral_ms = ?, cooperator_turns_per_hour = ?, no_progress_turns = ?, ambient_turns_per_hour = ?, answer_window_ms = ?, claim_wait_ms = ?,
session_policy = ?, session_budget_tokens = ?, session_pressure_percent = ?, session_participants = ?, session_revision = ?, local_only = ?, local_cooperator_id = ?
WHERE id = ?`
	// setStoppedSQL records the sequence of the event that stopped the whole work (work.State.StoppedSeq, IMPL-072 P9).
	setStoppedSQL = `UPDATE works SET stopped_seq = ? WHERE id = ?`
	// setCoopSQL records that Core announced the cooperation protocol for the work. It only ever sets the flag, and no
	// update of a configuration writes it, so a new revision does not clear it (K117).
	setCoopSQL = `UPDATE works SET coop = 1 WHERE id = ? AND coop = 0`
	// setFilesOutSQL records that Core announced the files of the texts of agents for the work; like the cooperation it is only ever set.
	setFilesOutSQL = `UPDATE works SET files_out = 1 WHERE id = ? AND files_out = 0`
	// setResourcesSQL records that Core announced work_resources_v1 for the work; like the cooperation it is only ever set.
	setResourcesSQL = `UPDATE works SET resources = 1 WHERE id = ? AND resources = 0`
	// setDecisionsSQL records that Core announced work_decisions_v1 for the work; like the resources it is only ever set.
	setDecisionsSQL = `UPDATE works SET decisions = 1 WHERE id = ? AND decisions = 0`
	// setHandoffSQL records that Core announced work_handoff_v1 for the work; like the journal it is only ever set.
	setHandoffSQL = `UPDATE works SET handoff = 1 WHERE id = ? AND handoff = 0`
	// setEngineerSQL records the engineering contract confirmed by Core.
	setEngineerSQL = `UPDATE works SET engineer = 1 WHERE id = ? AND engineer = 0`
	// setTaskSessionSQL records that Core announced work_task_session_v1 for the work; like the handoff it is only ever set.
	setTaskSessionSQL = `UPDATE works SET task_session = 1 WHERE id = ? AND task_session = 0`
	// setExchangeSQL records the latest answer of Core about the audience of the work: 1 allowed, 0 not (IMPL-072 A8, D-148 item 9).
	setExchangeSQL = `UPDATE works SET exchange = ? WHERE id = ? AND exchange <> ?`
	// selectWorkExchangeSQL reads the latest answer of Core about the audience of the work (IMPL-072 A8): the export withholds the words of its
	// exchanges while it is 0.
	selectWorkExchangeSQL = `SELECT exchange FROM works WHERE id = ?`
	// setServiceLimitsSQL records the limits of the policy Core froze, once: only a work that Core has not yet announced
	// the cooperation for takes them, and the announcement is recorded right after (K120).
	setServiceLimitsSQL = `UPDATE works SET inbox_turns_per_hour = ?, reconsider_min_ms = ?, reconsider_max_ms = ?, continues_per_item = ?,
provider_deferral_ms = ?, cooperator_turns_per_hour = ?, no_progress_turns = ?, ambient_turns_per_hour = ?, answer_window_ms = ?, claim_wait_ms = ?,
session_budget_tokens = ?, session_pressure_percent = ?, session_participants = ?
WHERE id = ? AND coop = 0`

	selectWorkIDsSQL = `SELECT id FROM works ORDER BY id`

	selectParticipantsSQL = `SELECT id, agent_id, default_role, kind, inbox_cursor FROM participants WHERE work_id = ? ORDER BY position`
	deleteParticipantsSQL = `DELETE FROM participants WHERE work_id = ?`
	insertParticipantSQL  = `INSERT INTO participants (work_id, position, id, agent_id, default_role, kind, inbox_cursor) VALUES (?, ?, ?, ?, ?, ?, ?)`
	updateInboxCursorSQL  = `UPDATE participants SET inbox_cursor = ? WHERE work_id = ? AND position = ?`

	selectParticipantRolesSQL = `SELECT position, role FROM participant_roles WHERE work_id = ? ORDER BY position, role_position`
	deleteParticipantRolesSQL = `DELETE FROM participant_roles WHERE work_id = ?`
	insertParticipantRoleSQL  = `INSERT INTO participant_roles (work_id, position, role_position, role) VALUES (?, ?, ?, ?)`

	selectParticipantRoleGrantsSQL = `SELECT position, grant_position, role_key, workspace, capabilities FROM participant_role_grants WHERE work_id = ? ORDER BY position, grant_position`
	deleteParticipantRoleGrantsSQL = `DELETE FROM participant_role_grants WHERE work_id = ?`
	insertParticipantRoleGrantSQL  = `INSERT INTO participant_role_grants (work_id, position, grant_position, role_key, workspace, capabilities) VALUES (?, ?, ?, ?, ?, ?)`

	selectWorkRolesSQL = `SELECT role_key, review_by, duty, takeover_by, batch_check, development_step FROM work_roles WHERE work_id = ? ORDER BY position`
	deleteWorkRolesSQL = `DELETE FROM work_roles WHERE work_id = ?`
	insertWorkRoleSQL  = `INSERT INTO work_roles (work_id, position, role_key, review_by, duty, takeover_by, batch_check, development_step) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`
	// The marks of the batches (IMPL-072 A7).
	selectBatchMarksSQL = `SELECT batch_id, outcome, digest, detail, seq FROM work_batch_marks WHERE work_id = ? ORDER BY position`
	upsertBatchMarkSQL  = `INSERT INTO work_batch_marks (work_id, batch_id, position, outcome, digest, detail, seq) VALUES (?, ?, ?, ?, ?, ?, ?)
ON CONFLICT (work_id, batch_id) DO UPDATE SET outcome = excluded.outcome, digest = excluded.digest, detail = excluded.detail, seq = excluded.seq`

	// The items carry the queue mark of the board of tasks (queue_role, queued_at_ms, after_items; IMPL-070, D-126), and the work carries its
	// claim wait (claim_wait_ms), so a reload keeps a queued task queued and the limit as it was recorded.
	selectItemsSQL = `SELECT i.id, i.author_id, i.lead_id, i.assignee_id, i.addressed_to, i.parent_id,
i.source_message_id, i.handover_to, i.state, i.wait_reason, i.failure_reason,
i.revision, i.accepted_seq, i.generation, i.attempts_used, i.role, i.review_of, i.fix_of, i.wait_detail,
i.kind, i.request_message_id, i.continues, i.condition, i.reconsider_at_ms,
i.observes_item, i.observe_since_seq, i.observe_up_to_seq, i.queue_role, i.queued_at_ms, i.after_items, i.takeover, i.review_held, i.renew_session,
i.report_of, i.answer_of, i.retried_generation, i.retried_seq, i.cooperator_retried, i.replaces, i.merge_of, i.merge_pin, i.part_return, g.goal
FROM items AS i JOIN item_goals AS g ON g.work_id = i.work_id AND g.item_id = i.id
WHERE i.work_id = ? ORDER BY i.position`
	insertItemSQL = `INSERT INTO items (work_id, id, position, author_id, lead_id, assignee_id, addressed_to,
parent_id, source_message_id, handover_to, state, wait_reason, failure_reason,
revision, accepted_seq, generation, attempts_used, role, review_of, fix_of, wait_detail,
kind, request_message_id, continues, condition, reconsider_at_ms,
observes_item, observe_since_seq, observe_up_to_seq, queue_role, queued_at_ms, after_items, takeover, review_held, renew_session, report_of, answer_of,
retried_generation, retried_seq, cooperator_retried, replaces, merge_of, merge_pin, part_return)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`
	updateItemSQL = `UPDATE items SET position = ?, author_id = ?, lead_id = ?, assignee_id = ?, addressed_to = ?,
parent_id = ?, source_message_id = ?, handover_to = ?, state = ?, wait_reason = ?,
failure_reason = ?, revision = ?, accepted_seq = ?, generation = ?, attempts_used = ?,
role = ?, review_of = ?, fix_of = ?, wait_detail = ?,
kind = ?, request_message_id = ?, continues = ?, condition = ?, reconsider_at_ms = ?,
observes_item = ?, observe_since_seq = ?, observe_up_to_seq = ?, queue_role = ?, queued_at_ms = ?, after_items = ?, takeover = ?, review_held = ?, renew_session = ?,
report_of = ?, answer_of = ?, retried_generation = ?, retried_seq = ?, cooperator_retried = ?, replaces = ?, merge_of = ?, merge_pin = ?, part_return = ?
WHERE work_id = ? AND id = ?`
	insertGoalSQL = `INSERT INTO item_goals (work_id, item_id, goal) VALUES (?, ?, ?)`
	// updateGoalSQL rewrites the goal of an item that was rewritten with a new revision (work.State.Retask, IMPL-070, D-126).
	updateGoalSQL = `UPDATE item_goals SET goal = ? WHERE work_id = ? AND item_id = ?`

	selectDependenciesSQL = `SELECT item_id, depends_on FROM item_dependencies WHERE work_id = ? ORDER BY item_id, position`
	deleteDependenciesSQL = `DELETE FROM item_dependencies WHERE work_id = ? AND item_id = ?`
	insertDependencySQL   = `INSERT INTO item_dependencies (work_id, item_id, position, depends_on) VALUES (?, ?, ?, ?)`

	selectAttemptsSQL = `SELECT id, item_id, generation, execution_request_id, participant_id, outcome, raw_output, started_at_ms, stale_conditions, failure_reason, refusal_code, handoff, continuation, context_tokens, output_tokens, idle_limit, reconciled_outcome
FROM attempts WHERE work_id = ? ORDER BY position`
	insertAttemptSQL = `INSERT INTO attempts (work_id, id, position, item_id, generation, execution_request_id, participant_id, outcome, raw_output, started_at_ms, stale_conditions, failure_reason, refusal_code, handoff, continuation, context_tokens, output_tokens, idle_limit, reconciled_outcome)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`
	updateAttemptSQL = `UPDATE attempts SET position = ?, item_id = ?, generation = ?, execution_request_id = ?,
participant_id = ?, outcome = ?, raw_output = ?, started_at_ms = ?, stale_conditions = ?, failure_reason = ?, refusal_code = ?, handoff = ?, continuation = ?, context_tokens = ?, output_tokens = ?, idle_limit = ?, reconciled_outcome = ?
WHERE work_id = ? AND id = ?`

	selectSnapshotsSQL = `SELECT attempt_id, config_revision, role, with_schema, context, schema_kind, inbox_up_to, conditions_up_to, events_up_to, session_key, resume_after, session_delta, session_renewed, session_revision, development, pressure_from, project_read FROM attempt_snapshots WHERE work_id = ?`
	insertSnapshotSQL  = `INSERT INTO attempt_snapshots (work_id, attempt_id, config_revision, role, with_schema, context, schema_kind, inbox_up_to, conditions_up_to, events_up_to, session_key, resume_after, session_delta, session_renewed, session_revision, development, pressure_from, project_read)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`

	selectResultsSQL = `SELECT attempt_id, item_id, result_attempt_id, submitted_by, text, service_action, project_delivery, to_person FROM results WHERE work_id = ?`
	insertResultSQL  = `INSERT INTO results (work_id, attempt_id, item_id, result_attempt_id, submitted_by, text, service_action, project_delivery, to_person)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`
	selectEvidenceSQL = `SELECT attempt_id, value FROM result_evidence WHERE work_id = ? ORDER BY attempt_id, position`
	insertEvidenceSQL = `INSERT INTO result_evidence (work_id, attempt_id, position, value) VALUES (?, ?, ?, ?)`

	selectMessagesSQL = `SELECT id, author_id, addressed_to, reply_to_question_id, text, item_id, seq, needs_clarification, reply, source_sheet_id
FROM messages WHERE work_id = ? ORDER BY position`
	insertMessageSQL = `INSERT INTO messages (work_id, id, position, author_id, addressed_to, reply_to_question_id,
text, item_id, seq, needs_clarification, reply, source_sheet_id)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`
	updateMessageLinkSQL = `UPDATE messages SET item_id = ?, needs_clarification = ? WHERE work_id = ? AND id = ?`

	selectQuestionsSQL = `SELECT id, item_id, asked_by, text, answer_message_id, addressed_to, to_person, seq, asked_at_ms, options, answered_seq,
COALESCE(NULLIF(relay_sheet, ''), sheet), choice, service_action, service_params FROM questions WHERE work_id = ? ORDER BY position`
	insertQuestionSQL = `INSERT INTO questions (work_id, id, position, item_id, asked_by, text, answer_message_id, addressed_to, to_person, seq, asked_at_ms, options, answered_seq, sheet, relay_sheet, choice, service_action, service_params)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`
	updateQuestionAnswerSQL = `UPDATE questions SET answer_message_id = ?, answered_seq = ? WHERE work_id = ? AND id = ?`

	selectPeerMessagesSQL = `SELECT id, from_id, to_id, kind, text, item_id, reply_to, question_id, seq, for_answer, service_action, service_params
FROM peer_messages WHERE work_id = ? ORDER BY position`
	insertPeerMessageSQL = `INSERT INTO peer_messages (work_id, id, position, from_id, to_id, kind, text, item_id, reply_to, question_id, seq, for_answer, service_action, service_params)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`

	selectConditionsSQL = `SELECT id, root_item_id, message_id, interpretation, author_id, seq, request_id
FROM conditions WHERE work_id = ? ORDER BY position`
	insertConditionSQL = `INSERT INTO conditions (work_id, id, position, root_item_id, message_id, interpretation, author_id, seq, request_id)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`

	selectFilesSQL = `SELECT id, message_id, name, content_type, bytes, sha256, state, reason, of_message, voice_duration_ms, voice_own FROM message_files WHERE work_id = ? ORDER BY position`
	insertFileSQL  = `INSERT INTO message_files (work_id, id, position, message_id, name, content_type, bytes, sha256, state, reason, of_message, voice_duration_ms, voice_own)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`
	updateFileSQL = `UPDATE message_files SET state = ?, reason = ? WHERE work_id = ? AND id = ?`

	selectOutFilesSQL = `SELECT id, text_kind, text_id, ordinal, name, content_type, bytes, sha256, source_id, state, reason FROM out_files WHERE work_id = ? ORDER BY position`
	insertOutFileSQL  = `INSERT INTO out_files (work_id, id, position, text_kind, text_id, ordinal, name, content_type, bytes, sha256, source_id, state, reason)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`
	updateOutFileSQL = `UPDATE out_files SET state = ?, reason = ? WHERE work_id = ? AND id = ?`

	selectSignalsSQL = `SELECT id, kind, item_id, basis_seq, to_id, detail, seq FROM signals WHERE work_id = ? ORDER BY position`
	insertSignalSQL  = `INSERT INTO signals (work_id, id, position, kind, item_id, basis_seq, to_id, detail, seq)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`

	selectResourceSQL = `SELECT kind, generation, state, path, git_dir, branch, base_commit, repo_dev, repo_ino, dir_dev, dir_ino, blocked, op_id, op_kind, op_outcome, op_reason, auto_release, result FROM work_resource WHERE work_id = ?`
	upsertResourceSQL = `INSERT INTO work_resource (work_id, kind, generation, state, path, git_dir, branch, base_commit, repo_dev, repo_ino, dir_dev, dir_ino, blocked, op_id, op_kind, op_outcome, op_reason, auto_release, result)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT (work_id) DO UPDATE SET result = excluded.result, kind = excluded.kind, generation = excluded.generation, state = excluded.state, path = excluded.path, git_dir = excluded.git_dir,
branch = excluded.branch, base_commit = excluded.base_commit, repo_dev = excluded.repo_dev, repo_ino = excluded.repo_ino, dir_dev = excluded.dir_dev, dir_ino = excluded.dir_ino,
blocked = excluded.blocked, op_id = excluded.op_id, op_kind = excluded.op_kind, op_outcome = excluded.op_outcome, op_reason = excluded.op_reason, auto_release = excluded.auto_release`

	selectShellReservesSQL = `SELECT id, session, tmux, generation, state, at_ms FROM work_shell_reserves WHERE work_id = ? ORDER BY at_ms, id`
	upsertShellReserveSQL  = `INSERT INTO work_shell_reserves (work_id, id, session, tmux, generation, state, at_ms) VALUES (?, ?, ?, ?, ?, ?, ?)
ON CONFLICT (work_id, id) DO UPDATE SET state = excluded.state, at_ms = excluded.at_ms`
	deleteShellReserveSQL = `DELETE FROM work_shell_reserves WHERE work_id = ? AND id = ?`

	selectHoldSQL = `SELECT reason, until_ms, seq FROM work_hold WHERE work_id = ?`
	upsertHoldSQL = `INSERT INTO work_hold (work_id, reason, until_ms, seq) VALUES (?, ?, ?, ?)
ON CONFLICT (work_id) DO UPDATE SET reason = excluded.reason, until_ms = excluded.until_ms, seq = excluded.seq`
	deleteHoldSQL = `DELETE FROM work_hold WHERE work_id = ?`

	selectProgressSQL = `SELECT idle, paused, kinds, last_attempt, moved_seq, review_item, review_prep, escalated, owner_paused FROM work_progress WHERE work_id = ?`
	upsertProgressSQL = `INSERT INTO work_progress (work_id, idle, paused, kinds, last_attempt, moved_seq, review_item, review_prep, escalated, owner_paused) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT (work_id) DO UPDATE SET idle = excluded.idle, paused = excluded.paused, kinds = excluded.kinds, last_attempt = excluded.last_attempt, moved_seq = excluded.moved_seq, review_item = excluded.review_item, review_prep = excluded.review_prep, escalated = excluded.escalated, owner_paused = excluded.owner_paused`
	deleteProgressSQL = `DELETE FROM work_progress WHERE work_id = ?`

	decisionFields        = "id, text, source_message_id, at_ms, inherited, removed, removed_at_ms, kind, condition_key, basis, quote, source_work_id, source_title, owner_id, roots, removed_by"
	selectDecisionsSQL    = "SELECT " + decisionFields + ` FROM work_decisions WHERE work_id = ? ORDER BY position`
	insertDecisionSQL     = `INSERT INTO work_decisions (work_id, position, ` + decisionFields + `) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`
	updateConditionSQL    = `UPDATE work_decisions SET at_ms=?, removed=?, removed_at_ms=?, roots=?, removed_by=? WHERE work_id=? AND position=? AND kind='done_when'`
	removeDecisionSQL     = `UPDATE work_decisions SET removed = 1, removed_at_ms = ? WHERE work_id = ? AND position = ? AND removed = 0`
	selectContinuationSQL = `SELECT source_work_id, source_title, note_digest, branch_ref, base_commit, attached_at_ms, text FROM work_continuations WHERE work_id = ?`
	insertContinuationSQL = `INSERT INTO work_continuations (work_id, source_work_id, source_title, note_digest, branch_ref, base_commit, attached_at_ms, text) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`
	selectStatusSQL       = `SELECT version, text, basis_seq, author_id, at_ms FROM work_status WHERE work_id = ?`
	upsertStatusSQL       = `INSERT INTO work_status (work_id, version, text, basis_seq, author_id, at_ms) VALUES (?, ?, ?, ?, ?, ?)
ON CONFLICT (work_id) DO UPDATE SET version = excluded.version, text = excluded.text, basis_seq = excluded.basis_seq,
author_id = excluded.author_id, at_ms = excluded.at_ms`

	insertEventSQL = `INSERT INTO events (work_id, seq, kind, item_id, command_ref, origin, at, payload, digest)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`
	selectEventsSQL = `SELECT seq, kind, item_id, command_ref, origin, at, payload, digest
FROM events WHERE work_id = ? AND seq >= ? ORDER BY seq LIMIT ?`

	selectProjectionSQL      = `SELECT pushed_seq, projection_state, local_only FROM works WHERE id = ?`
	selectTailSQL            = `SELECT next_seq - 1 FROM works WHERE id = ?`
	updatePushedSeqSQL       = `UPDATE works SET pushed_seq = ? WHERE id = ?`
	updateProjectionStateSQL = `UPDATE works SET projection_state = ? WHERE id = ?`
	advanceNextSeqSQL        = `UPDATE works SET next_seq = ?, projection_state = CASE WHEN projection_state = ? THEN '' ELSE projection_state END WHERE id = ?`

	insertOutboxSQL = `INSERT INTO outbox (work_id, kind, execution_request_id, item_id, generation, participant_id)
VALUES (?, ?, ?, ?, ?, ?)`
	selectPendingSQL = `SELECT id, work_id, kind, execution_request_id, item_id, generation, participant_id
FROM outbox WHERE delivered_at IS NULL ORDER BY id LIMIT ?`
	markOutboxAcceptedSQL = `UPDATE outbox SET accepted = 1 WHERE id = ? AND kind = 'execute'`
	ackOutboxSQL          = `UPDATE outbox SET delivered_at = ? WHERE id = ? AND delivered_at IS NULL RETURNING accepted`
	countOutboxSQL        = `SELECT COUNT(*) FROM outbox WHERE id = ?`

	upsertFolderSQL = `INSERT INTO work_folders (work_id, path, mode) VALUES (?, ?, ?)
ON CONFLICT (work_id) DO UPDATE SET path = excluded.path, mode = excluded.mode, generation = work_folders.generation + 1`
	selectFolderGenerationSQL = `SELECT generation FROM work_folders WHERE work_id = ?`
	selectFolderSQL           = `SELECT path, mode, container_id FROM work_folders WHERE work_id = ?`
	selectFolderByIDSQL       = `SELECT work_id, path, mode FROM work_folders WHERE container_id = ?`
	setContainerSQL           = `INSERT INTO work_folders (work_id, path, mode, container_id) VALUES (?, '', 'none', ?)
ON CONFLICT (work_id) DO UPDATE SET container_id = excluded.container_id`
	queuedRegisterSQL = `SELECT COUNT(*) FROM outbox WHERE work_id = ? AND kind = ? AND delivered_at IS NULL`

	selectSecretSQL = `SELECT value FROM local_secrets WHERE name = ?` //nolint:gosec // G101 false positive: a SQL query that reads a stored value, no credential is held here
	insertSecretSQL = `INSERT OR IGNORE INTO local_secrets (name, value) VALUES (?, ?)`

	selectPeerFoldersSQL = `SELECT f.work_id, f.path,
EXISTS (SELECT 1 FROM items AS i WHERE i.work_id = f.work_id AND i.state NOT IN ('done', 'stopped', 'failed', 'split_into') AND i.kind NOT IN ('inbox', 'coordination', 'observation', 'coop_review')),
r.work_id IS NOT NULL, COALESCE(r.repo_dev, 0), COALESCE(r.repo_ino, 0)
FROM work_folders AS f JOIN works AS w ON w.id = f.work_id LEFT JOIN work_resource AS r ON r.work_id = f.work_id
WHERE f.work_id <> ? AND f.mode <> 'none' AND f.path <> '' ORDER BY f.work_id`
	selectResourceWorksSQL  = `SELECT work_id FROM work_resource ORDER BY work_id`
	bumpFolderGenerationSQL = `UPDATE work_folders SET generation = generation + 1 WHERE work_id = ?`

	selectOtherFoldersSQL = `SELECT f.path FROM work_folders AS f JOIN works AS w ON w.id = f.work_id
WHERE f.work_id <> ? AND f.mode <> 'none' AND f.path <> '' ORDER BY f.work_id`
)

// SQL statements of the creation memo (IMPL-067 B5a).
const (
	selectCreationSQL = `SELECT attempt, revision, state, direct FROM work_creations WHERE work_id = ?`
	// beginCreationSQL replaces the memo of an older attempt, whatever its state; the same attempt and a newer one are
	// kept, so a closed attempt is never reopened.
	beginCreationSQL = `INSERT INTO work_creations (work_id, attempt, revision, state, direct) VALUES (?, ?, ?, 'open', ?)
ON CONFLICT (work_id) DO UPDATE SET attempt = excluded.attempt, revision = excluded.revision, state = 'open', direct = excluded.direct, project_source = ''
WHERE work_creations.attempt < excluded.attempt`
	registerCreationSQL = `UPDATE work_creations SET state = 'registered' WHERE work_id = ? AND attempt = ? AND state IN ('open', 'abandoned')`
	closeCreationSQL    = `UPDATE work_creations SET state = ? WHERE work_id = ? AND attempt = ? AND state = 'open'`
	openCreationSQL     = `SELECT attempt FROM work_creations WHERE work_id = ? AND state = 'open'`
)

// chooseFolderSQL stores the folder the owner chose for a work id in one statement that never touches the folder of a
// registered work: the insert and the conflict update both run only while no works row exists, so the registration
// that commits first wins whatever the order of the two callers (IMPL-067 B5 R3-5b, D-113).
const chooseFolderSQL = `INSERT INTO work_folders (work_id, path, mode)
SELECT ?, ?, ? WHERE NOT EXISTS (SELECT 1 FROM works WHERE id = ?)
ON CONFLICT (work_id) DO UPDATE SET path = excluded.path, mode = excluded.mode, generation = work_folders.generation + 1
WHERE NOT EXISTS (SELECT 1 FROM works WHERE id = work_folders.work_id)`
