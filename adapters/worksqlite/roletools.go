package worksqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/shanja-glinka/agent-threads/services/main/internal/app/skilllibrary"
	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/workrole"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
)

// The decisions of the owner on a tool of a role, as the computer keeps them (IMPL-070 B5a, D-129 item 3).
const (
	// ToolAllowed is the decision of an owner who allowed the exact command on this computer.
	ToolAllowed = workstate.ToolAllowed
	// ToolRefused is the decision of an owner who refused it; it blocks the tool until the owner allows it (D-137).
	ToolRefused = workstate.ToolRefused
)

// StoredTool is a tool of a role of a work with the decision of the owner of the work on it.
type StoredTool = workstate.StoredTool

// ToolCall is one recorded call of a tool.
type ToolCall = workstate.ToolCall

var _ workstate.RoleToolStore = (*Store)(nil)

// ReplaceRoleTools stores the tools of the roles of a work as its registration carried them, replacing what the work held:
// roles that no longer have a tool lose it. A tool that does not pass the rules of form is an error and nothing is stored.
// An empty set clears the work's tools. A tool whose command only changed its program name takes the decision of the owner on the
// command it had before (IMPL-084, D-191); see [copyRenamedAllowances].
func (s *Store) ReplaceRoleTools(ctx context.Context, workID string, byRole map[string][]workrole.Tool, marks ...workstate.RoleToolKey) error {
	if workID == "" {
		return errors.New("worksqlite: work id is required")
	}
	checked := make(map[string][]workrole.Tool, len(byRole))
	for role, tools := range byRole {
		if role == "" {
			return errors.New("worksqlite: role key is required")
		}
		v, err := workrole.ValidateTools(tools)
		if err != nil {
			return fmt.Errorf("worksqlite: tools of role %q: %w", role, err)
		}
		checked[role] = v
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("replace tools of work %q: %w", workID, err)
	}
	previousForeign, err := knownForeignRoleTools(ctx, tx, workID)
	if err != nil {
		return rollbackAfter(tx, err)
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM role_tools WHERE work_id = ?`, workID); err != nil {
		return rollbackAfter(tx, fmt.Errorf("replace tools of work %q: %w", workID, err))
	}
	for role, tools := range checked {
		for i, t := range tools {
			raw, err := json.Marshal(t)
			if err != nil {
				return rollbackAfter(tx, fmt.Errorf("encode tool %q: %w", t.Name, err))
			}
			digest := t.Fingerprint()
			foreign := sql.NullBool{Valid: true}
			if i := slices.IndexFunc(marks, func(m workstate.RoleToolKey) bool { return m.RoleKey == role && m.Name == t.Name }); i >= 0 {
				foreign = sql.NullBool{Bool: true, Valid: !marks[i].Unclassified}
			}
			if previousForeign[[2]string{role, digest}] {
				foreign = sql.NullBool{Bool: true, Valid: true}
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO role_tools (work_id, role_key, position, name, digest, tool, foreign_command) VALUES (?, ?, ?, ?, ?, ?, ?)`,
				workID, role, i, t.Name, digest, string(raw), foreign); err != nil {
				return rollbackAfter(tx, fmt.Errorf("store tool %q: %w", t.Name, err))
			}
		}
	}
	if err := copyRenamedAllowances(ctx, tx, workID, checked); err != nil {
		return rollbackAfter(tx, err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("replace tools of work %q: %w", workID, err)
	}
	return nil
}

// knownForeignRoleTools preserves the requirement for an unchanged command after server rollback. A missing foreign flag in an
// assembly can come from an older server, so a command already marked foreign still needs a live answer.
func knownForeignRoleTools(ctx context.Context, tx *sql.Tx, workID string) (map[[2]string]bool, error) {
	rows, err := tx.QueryContext(ctx, `SELECT role_key, digest FROM role_tools WHERE work_id = ? AND foreign_command = 1`, workID)
	if err != nil {
		return nil, fmt.Errorf("read known foreign role tools: %w", err)
	}
	defer func() { _ = rows.Close() }()
	known := make(map[[2]string]bool)
	for rows.Next() {
		var key [2]string
		if err := rows.Scan(&key[0], &key[1]); err != nil {
			return nil, fmt.Errorf("read known foreign role tool: %w", err)
		}
		known[key] = true
	}
	return known, rows.Err()
}

const listRoleToolsSQL = `
SELECT t.work_id, COALESCE(w.owner_id, ''), t.role_key, t.tool, t.digest, t.foreign_command, a.tool_digest IS NOT NULL, COALESCE(a.decision, '')
FROM role_tools t
LEFT JOIN works w ON w.id = t.work_id
LEFT JOIN role_tool_allowances a ON a.owner_id = w.owner_id AND a.tool_digest = t.digest`

// RoleTools lists the tools of the roles with the decision of the owner on each, in the order of work, role and position. An
// empty workID lists every work; a roleKey narrows it to one role. A tool of a work that is not registered has no owner and never runs:
// the decision is the owner's, and the tool runs only for a registered work (D-137).
func (s *Store) RoleTools(ctx context.Context, workID, roleKey string) ([]StoredTool, error) {
	return roleToolsOf(ctx, s.db, workID, roleKey)
}

func roleToolsOf(ctx context.Context, db querier, workID, roleKey string) ([]StoredTool, error) {
	q := listRoleToolsSQL + ` WHERE (? = '' OR t.work_id = ?) AND (? = '' OR t.role_key = ?) ORDER BY t.work_id, t.role_key, t.position`
	rows, err := db.QueryContext(ctx, q, workID, workID, roleKey, roleKey)
	if err != nil {
		return nil, fmt.Errorf("list role tools: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []StoredTool
	for rows.Next() {
		var (
			st       StoredTool
			raw      string
			decided  bool
			decision string
		)
		if err := rows.Scan(&st.WorkID, &st.OwnerID, &st.RoleKey, &raw, &st.Digest, &st.Foreign, &decided, &decision); err != nil {
			return nil, fmt.Errorf("read role tool: %w", err)
		}
		if err := json.Unmarshal([]byte(raw), &st.Tool); err != nil {
			return nil, fmt.Errorf("decode role tool of work %q: %w", st.WorkID, err)
		}
		// The stored digest must be the tool's own; a row whose tool no longer fits its digest is never trusted.
		if st.Tool.Fingerprint() != st.Digest {
			return nil, fmt.Errorf("worksqlite: role tool %q of work %q does not match its digest", st.Tool.Name, st.WorkID)
		}
		// A tool with no decision runs (D-137): no row of the owner for this fingerprint. A stored refusal blocks it, and a
		// stored value that is not the word of an allowance blocks it too, the empty one included, so a damaged row never
		// shows a tool as allowed while ToolDecision refuses it.
		st.State = ToolRefused
		if !decided || decision == ToolAllowed {
			st.State = ToolAllowed
		}
		out = append(out, st)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list role tools: %w", err)
	}
	return out, nil
}

// MarkRoleToolTrusted records Core's classification while the exact command is still a legacy row.
func (s *Store) MarkRoleToolTrusted(ctx context.Context, workID, roleKey, digest string) error {
	if _, err := s.db.ExecContext(ctx, `UPDATE role_tools SET foreign_command = 0
WHERE work_id = ? AND role_key = ? AND digest = ? AND foreign_command IS NULL`, workID, roleKey, digest); err != nil {
		return fmt.Errorf("record trusted role tool: %w", err)
	}
	return nil
}

// SetRoleToolsStale keeps whether the tools of the work wait for Core to say who wrote them.
func (s *Store) SetRoleToolsStale(ctx context.Context, workID string, stale bool) error {
	query := `DELETE FROM role_tools_refresh WHERE work_id = ?`
	if stale {
		query = `INSERT OR IGNORE INTO role_tools_refresh (work_id) VALUES (?)`
	}
	if _, err := s.db.ExecContext(ctx, query, workID); err != nil {
		return fmt.Errorf("mark the tools of work %q: %w", workID, err)
	}
	return nil
}

// StaleRoleTools lists the works whose tools wait for Core to say who wrote them, or only the one named, with the assembly revision each runs on.
func (s *Store) StaleRoleTools(ctx context.Context, workID string) ([]workstate.WorkRevision, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT w.id, w.config_revision FROM role_tools_refresh r JOIN works w ON w.id = r.work_id
WHERE ?1 = '' OR w.id = ?1 ORDER BY w.id`, workID)
	if err != nil {
		return nil, fmt.Errorf("list works with stale tools: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []workstate.WorkRevision
	for rows.Next() {
		var w workstate.WorkRevision
		if err := rows.Scan(&w.WorkID, &w.Revision); err != nil {
			return nil, fmt.Errorf("read a work with stale tools: %w", err)
		}
		out = append(out, w)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for i := range out {
		if err := s.pinnedAssembly(ctx, &out[i]); err != nil {
			return nil, fmt.Errorf("read the assembly of work %q: %w", out[i].WorkID, err)
		}
	}
	return out, nil
}

// pinnedAssembly replaces the revision of a changed policy, which names no assembly, with the assembly revision the work still runs on.
func (s *Store) pinnedAssembly(ctx context.Context, w *workstate.WorkRevision) error {
	policies, err := s.PolicyRegistrationHistory(ctx, w.WorkID)
	if err != nil {
		return err
	}
	if current, ok, err := s.LatestPolicyRegistration(ctx, w.WorkID); err != nil {
		return err
	} else if ok {
		policies = append(policies, current)
	}
	policy := func(revision string) bool {
		return slices.ContainsFunc(policies, func(p workstate.ServicePolicyRegistration) bool { return p.Revision == revision })
	}
	if !policy(w.Revision) {
		return nil
	}
	revisions, err := s.WorkConfigRevisions(ctx, w.WorkID)
	if err != nil {
		return err
	}
	for _, revision := range slices.Backward(revisions) {
		if !policy(revision) {
			w.Revision = revision
			return nil
		}
	}
	return nil
}

// copyAllowanceSQL copies the decision of the previous fingerprint to the new one, with its owner, its decision and its time. A
// decision that already exists for the new fingerprint is kept, so a repeated copy changes nothing.
const copyAllowanceSQL = `INSERT INTO role_tool_allowances (owner_id, tool_digest, decision, decided_at_ms)
SELECT owner_id, ?, decision, decided_at_ms FROM role_tool_allowances WHERE owner_id = ? AND tool_digest = ?
ON CONFLICT (owner_id, tool_digest) DO NOTHING`

// copyRenamedAllowances gives every tool of the work whose command differs from the one it had before only in the program name the
// decision the owner made on the earlier command: the row of the previous fingerprint is copied to the new one, keeping its owner
// and its time. A work without an owner, and a tool with no previous name, copy nothing.
func copyRenamedAllowances(ctx context.Context, tx *sql.Tx, workID string, byRole map[string][]workrole.Tool) error {
	var owner string
	err := tx.QueryRowContext(ctx, `SELECT COALESCE(owner_id, '') FROM works WHERE id = ?`, workID).Scan(&owner)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read the owner of work %q: %w", workID, err)
	}
	if owner == "" {
		return nil
	}
	for _, tools := range byRole {
		for _, t := range tools {
			command, ok := skilllibrary.PreviousCommand(t.Command)
			if !ok {
				continue
			}
			before := t
			before.Command = command
			if _, err := tx.ExecContext(ctx, copyAllowanceSQL, t.Fingerprint(), owner, before.Fingerprint()); err != nil {
				return fmt.Errorf("copy the decision on tool %q: %w", t.Name, err)
			}
		}
	}
	return nil
}

// ToolDecision returns the decision of the owner on the tool with the fingerprint: [ToolRefused] when the owner refused it and
// [ToolAllowed] otherwise, also when the owner has not decided (D-137). A stored value that is neither word counts as a refusal.
func (s *Store) ToolDecision(ctx context.Context, ownerID, digest string) (string, error) {
	var decision string
	err := s.db.QueryRowContext(ctx, `SELECT decision FROM role_tool_allowances WHERE owner_id = ? AND tool_digest = ?`, ownerID, digest).Scan(&decision)
	if errors.Is(err, sql.ErrNoRows) {
		return ToolAllowed, nil
	}
	if err != nil {
		return "", fmt.Errorf("read tool decision: %w", err)
	}
	if decision == ToolAllowed {
		return ToolAllowed, nil
	}
	return ToolRefused, nil
}

// DecideTool records the decision of the owner on the tool with the fingerprint, replacing an earlier one: a refusal is
// remembered until the owner allows. It is written only by the terminal command of this computer (D-137).
func (s *Store) DecideTool(ctx context.Context, ownerID, digest string, allow bool, atMs int64) error {
	if ownerID == "" || digest == "" {
		return errors.New("worksqlite: a tool decision needs the owner and the fingerprint")
	}
	decision := ToolRefused
	if allow {
		decision = ToolAllowed
	}
	if _, err := s.db.ExecContext(ctx, `INSERT INTO role_tool_allowances (owner_id, tool_digest, decision, decided_at_ms) VALUES (?, ?, ?, ?)
ON CONFLICT (owner_id, tool_digest) DO UPDATE SET decision = excluded.decision, decided_at_ms = excluded.decided_at_ms`,
		ownerID, digest, decision, atMs); err != nil {
		return fmt.Errorf("store tool decision: %w", err)
	}
	return nil
}

// ToolOwners returns the owners of the registered works that hold a tool with the fingerprint, sorted; the owner whose decision
// a terminal command records is among them.
func (s *Store) ToolOwners(ctx context.Context, digest string) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT DISTINCT w.owner_id FROM role_tools t JOIN works w ON w.id = t.work_id WHERE t.digest = ? ORDER BY w.owner_id`, digest)
	if err != nil {
		return nil, fmt.Errorf("read tool owners: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []string
	for rows.Next() {
		var o string
		if err := rows.Scan(&o); err != nil {
			return nil, fmt.Errorf("read tool owner: %w", err)
		}
		out = append(out, o)
	}
	return out, rows.Err()
}

// RecordToolCall keeps the fact that a tool was called and how it ended. The output and the values of the arguments are never
// kept (D-129 item 6).
func (s *Store) RecordToolCall(ctx context.Context, workID, executionRequestID, roleKey, toolName, digest, outcome string, atMs int64) error {
	_, err := s.BeginToolCall(ctx, ToolCall{
		WorkID: workID, ExecutionRequestID: executionRequestID, RoleKey: roleKey, ToolName: toolName, Digest: digest, Outcome: outcome, CalledAtMs: atMs,
	})
	return err
}

// BeginToolCall keeps a call before its program starts (D-245) and returns its number. A Telegram grant keeps its peer from the moment it is recorded
// (IMPL-084 phase 4-T), so the sweep can ask the owner about it by name. The column bounds the peer to 256 bytes.
func (s *Store) BeginToolCall(ctx context.Context, call ToolCall) (int64, error) {
	digest := call.Digest
	if call.InvocationDigest != "" {
		digest += ":" + call.InvocationDigest
	}
	res, err := s.db.ExecContext(ctx, `INSERT INTO role_tool_calls (work_id, execution_request_id, role_key, tool_name, tool_digest, outcome, peer, called_at_ms, external) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		call.WorkID, call.ExecutionRequestID, call.RoleKey, call.ToolName, digest, call.Outcome, call.Peer, call.CalledAtMs, boolInt(call.External))
	if err != nil {
		return 0, fmt.Errorf("record tool call: %w", err)
	}
	return res.LastInsertId()
}

// EndToolCall writes the outcome of a call that was begun and has none yet.
func (s *Store) EndToolCall(ctx context.Context, id int64, outcome string) error {
	res, err := s.db.ExecContext(ctx, `UPDATE role_tool_calls SET outcome = ? WHERE id = ? AND outcome = ?`, outcome, id, workstate.ToolStarted)
	if err != nil {
		return fmt.Errorf("record the end of a tool call: %w", err)
	}
	if n, err := res.RowsAffected(); err != nil || n != 1 {
		return errors.Join(errors.New("worksqlite: the tool call was not begun or has ended"), err)
	}
	return nil
}

// ToolCalls returns the recorded calls of a work, oldest first.
func (s *Store) ToolCalls(ctx context.Context, workID string) ([]ToolCall, error) {
	return queryAll(ctx, s.db, selectToolCallsSQL, scanToolCall, workID)
}

const selectToolCallsSQL = `SELECT work_id, execution_request_id, role_key, tool_name, tool_digest, outcome, peer, called_at_ms, external FROM role_tool_calls WHERE work_id = ? ORDER BY id`

func scanToolCall(rows *sql.Rows) (ToolCall, error) {
	var c ToolCall
	err := rows.Scan(&c.WorkID, &c.ExecutionRequestID, &c.RoleKey, &c.ToolName, &c.Digest, &c.Outcome, &c.Peer, &c.CalledAtMs, &c.External)
	// scanToolCall reads the invocation suffix of a command; older rows and Telegram grants have only the tool digest.
	if c.External && !strings.HasPrefix(c.Outcome, "telegram_") {
		c.Digest, c.InvocationDigest, _ = strings.Cut(c.Digest, ":")
	}
	return c, err
}

// PruneSettledTelegramCalls removes, at most limit rows at a time, the calls of Telegram tools recorded before beforeMs for writes that have
// ended. A write is every row of one work, execution and digest; all its rows go once its latest row is a settled outcome, so a write that is
// still authorized or unknown keeps every row. It returns how many rows it removed (IMPL-084 R14, D-191 item 6).
func (s *Store) PruneSettledTelegramCalls(ctx context.Context, beforeMs int64, limit int) (int64, error) {
	if limit < 1 {
		return 0, nil
	}
	res, err := s.db.ExecContext(ctx, `DELETE FROM role_tool_calls WHERE id IN (
		SELECT c.id FROM role_tool_calls AS c
		WHERE substr(c.tool_name, 1, 9) = 'telegram_' AND c.called_at_ms < ?
		  AND (SELECT l.outcome FROM role_tool_calls AS l
		       WHERE l.work_id = c.work_id AND l.execution_request_id = c.execution_request_id
		         AND l.tool_name = c.tool_name AND l.tool_digest = c.tool_digest
		       ORDER BY l.id DESC LIMIT 1) IN (?, ?, ?, ?, ?)
		ORDER BY c.id LIMIT ?)`, beforeMs,
		// The outcomes that end a Telegram write: the receipt of Telegram, the owner's word, or a closed grant (the work runtime records them last).
		"telegram_confirmed", "telegram_failed", "telegram_confirmed_by_owner", "telegram_not_sent", "telegram_unknown_closed", limit)
	if err != nil {
		return 0, fmt.Errorf("prune telegram tool calls: %w", err)
	}
	removed, err := res.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("count pruned telegram tool calls: %w", err)
	}
	return removed, nil
}
