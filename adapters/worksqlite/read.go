package worksqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// Works returns the ids of every registered work in ascending order.
func (s *Store) Works(ctx context.Context) ([]string, error) {
	return queryAll(ctx, s.db, selectWorkIDsSQL, scanWorkID)
}

// scanWorkID reads one work id.
func scanWorkID(rows *sql.Rows) (string, error) {
	var id string
	err := rows.Scan(&id)
	return id, err
}

// querier is the read side shared by *sql.DB and *sql.Tx.
type querier interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// Load returns the current state of the work, read in one snapshot, or
// [workstate.ErrUnknownWork] when the work is not registered.
func (s *Store) Load(ctx context.Context, workID string) (work.State, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return work.State{}, fmt.Errorf("begin work read: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	state, registered, err := loadState(ctx, tx, workID)
	if err != nil {
		return work.State{}, err
	}
	if !registered {
		return work.State{}, workstate.ErrUnknownWork
	}
	return state, nil
}

// loadState reads the state of the work. The bool is false when the work is not
// registered, and then the state is the zero State.
func loadState(ctx context.Context, q querier, workID string) (work.State, bool, error) {
	var (
		w    work.Work
		next int64
		coop int64
		out  int64
		res  int64
		dec  int64
		hof  int64
		eng  int64
		tse  int64
		wxe  int64
		// sessionParticipants is the column of the settings of the session of single participants (IMPL-072, D-148).
		sessionParticipants string
		// stopped is the sequence of the event that stopped the whole work (IMPL-072 P9), 0 while it runs.
		stopped int64
	)
	err := q.QueryRowContext(ctx, selectWorkSQL, workID).Scan(&w.ID, &w.OwnerID, &w.RepresentativeID,
		&w.ConfigRevision, &w.Limits.MaxParallelPerParticipant, &w.Limits.MaxAttempts, &w.Limits.MaxReviewRounds, &next,
		&w.Limits.InboxTurnsPerHour, &w.Limits.ReconsiderMinMs, &w.Limits.ReconsiderMaxMs, &w.Limits.ContinuesPerItem,
		&w.Limits.ProviderDeferralMs, &w.Limits.CooperatorTurnsPerHour, &w.Limits.NoProgressTurns, &w.Limits.AmbientTurnsPerHour,
		&w.Limits.AnswerWindowMs, &w.Limits.ClaimWaitMs, &coop, &out, &res, &dec, &hof, &eng, &tse, &wxe, &w.SessionPolicy,
		&w.Limits.SessionBudgetTokens, &w.Limits.SessionPressurePercent, &sessionParticipants, &w.SessionRevision, &stopped, &w.LocalOnly, &w.LocalCooperatorID)
	if errors.Is(err, sql.ErrNoRows) {
		return work.State{}, false, nil
	}
	if err != nil {
		return work.State{}, false, fmt.Errorf("read work %q: %w", workID, err)
	}
	if w.Limits.SessionParticipants, err = readSessionParticipants(sessionParticipants); err != nil {
		return work.State{}, false, fmt.Errorf("read work %q: %w", workID, err)
	}
	w.Coop, w.FilesOut, w.Resources, w.Decisions, w.Handoff, w.Engineer, w.TaskSession, w.Exchange = coop != 0, out != 0, res != 0, dec != 0, hof != 0, eng != 0, tse != 0, wxe != 0
	if w.Participants, err = queryAll(ctx, q, selectParticipantsSQL, scanParticipant, workID); err != nil {
		return work.State{}, false, err
	}
	if err := attachParticipantRoles(ctx, q, workID, w.Participants); err != nil {
		return work.State{}, false, err
	}
	if err := attachParticipantRoleGrants(ctx, q, workID, w.Participants); err != nil {
		return work.State{}, false, err
	}
	if w.Roles, err = queryAll(ctx, q, selectWorkRolesSQL, scanWorkRole, workID); err != nil {
		return work.State{}, false, err
	}
	items, err := queryAll(ctx, q, selectItemsSQL, scanItem(workID), workID)
	if err != nil {
		return work.State{}, false, err
	}
	if err := attachDependencies(ctx, q, workID, items); err != nil {
		return work.State{}, false, err
	}
	attempts, err := queryAll(ctx, q, selectAttemptsSQL, scanAttempt, workID)
	if err != nil {
		return work.State{}, false, err
	}
	if err := attachResults(ctx, q, workID, attempts); err != nil {
		return work.State{}, false, err
	}
	if err := attachSnapshots(ctx, q, workID, w.ConfigRevision, attempts); err != nil {
		return work.State{}, false, err
	}
	messages, err := queryAll(ctx, q, selectMessagesSQL, scanMessage, workID)
	if err != nil {
		return work.State{}, false, err
	}
	questions, err := queryAll(ctx, q, selectQuestionsSQL, scanQuestion, workID)
	if err != nil {
		return work.State{}, false, err
	}
	peers, err := queryAll(ctx, q, selectPeerMessagesSQL, scanPeerMessage, workID)
	if err != nil {
		return work.State{}, false, err
	}
	conditions, err := queryAll(ctx, q, selectConditionsSQL, scanCondition, workID)
	if err != nil {
		return work.State{}, false, err
	}
	files, err := queryAll(ctx, q, selectFilesSQL, scanFile, workID)
	if err != nil {
		return work.State{}, false, err
	}
	outFiles, err := queryAll(ctx, q, selectOutFilesSQL, scanOutFile, workID)
	if err != nil {
		return work.State{}, false, err
	}
	signals, err := queryAll(ctx, q, selectSignalsSQL, scanSignal, workID)
	if err != nil {
		return work.State{}, false, err
	}
	hold, err := readHold(ctx, q, workID)
	if err != nil {
		return work.State{}, false, err
	}
	progress, err := readProgress(ctx, q, workID)
	if err != nil {
		return work.State{}, false, err
	}
	status, err := readStatus(ctx, q, workID)
	if err != nil {
		return work.State{}, false, err
	}
	continuation, err := readContinuation(ctx, q, workID)
	if err != nil {
		return work.State{}, false, err
	}
	trial, err := readTrial(ctx, q, workID)
	if err != nil {
		return work.State{}, false, err
	}
	resource, err := readResource(ctx, q, workID)
	if err != nil {
		return work.State{}, false, err
	}
	decisions, err := queryAll(ctx, q, selectDecisionsSQL, scanDecision, workID)
	if err != nil {
		return work.State{}, false, err
	}
	exchanges, err := queryAll(ctx, q, selectExchangesSQL, scanExchange, workID)
	if err != nil {
		return work.State{}, false, err
	}
	marks, err := queryAll(ctx, q, selectBatchMarksSQL, scanBatchMark, workID)
	if err != nil {
		return work.State{}, false, err
	}
	project, err := readProject(ctx, q, workID)
	if err != nil {
		return work.State{}, false, err
	}
	state := work.State{
		Trial:        trial,
		Project:      project,
		Decisions:    decisions,
		Exchanges:    exchanges,
		BatchMarks:   marks,
		Continuation: continuation,
		Resource:     resource,
		Work:         w,
		Items:        items,
		Attempts:     attempts,
		Questions:    questions,
		Messages:     messages,
		Files:        files,
		OutFiles:     outFiles,
		PeerMessages: peers,
		Conditions:   conditions,
		Signals:      signals,
		Hold:         hold,
		Progress:     progress,
		Status:       status,
		StoppedSeq:   stopped,
		NextSeq:      next,
	}
	if stopped < 0 || stopped >= next {
		// A stop names an event of the journal; anything else is a damaged row, and a stopped work must not be read as running.
		return work.State{}, false, fmt.Errorf("read work %q: stopped at sequence %d outside the journal (next %d)", workID, stopped, next)
	}
	if err := state.CheckProjectReferences(); err != nil {
		return work.State{}, false, fmt.Errorf("read project references: %w", err)
	}
	return state, true, nil
}

// attachDependencies sets the dependencies of every item from the rows of the work.
func attachDependencies(ctx context.Context, q querier, workID string, items []work.Item) error {
	deps, err := queryAll(ctx, q, selectDependenciesSQL, scanDependency, workID)
	if err != nil {
		return err
	}
	index := make(map[string]int, len(items))
	for i := range items {
		index[items[i].ID] = i
	}
	for _, d := range deps {
		i, ok := index[d.itemID]
		if !ok {
			return fmt.Errorf("worksqlite: dependency of unknown item %q in work %q", d.itemID, workID)
		}
		items[i].DependsOn = append(items[i].DependsOn, d.dependsOn)
	}
	return nil
}

// attachParticipantRoles sets the roles of every participant from the rows of the work. A participant without rows
// keeps nil roles, as a participant registered before roles existed.
func attachParticipantRoles(ctx context.Context, q querier, workID string, participants []work.Participant) error {
	rows, err := queryAll(ctx, q, selectParticipantRolesSQL, scanParticipantRole, workID)
	if err != nil {
		return err
	}
	for _, r := range rows {
		if r.position < 0 || r.position >= len(participants) {
			return fmt.Errorf("worksqlite: role of unknown participant position %d in work %q", r.position, workID)
		}
		participants[r.position].Roles = append(participants[r.position].Roles, r.role)
	}
	return nil
}

// attachParticipantRoleGrants sets only the role grants that have rows. A role without a row remains unknown.
func attachParticipantRoleGrants(ctx context.Context, q querier, workID string, participants []work.Participant) error {
	rows, err := queryAll(ctx, q, selectParticipantRoleGrantsSQL, scanParticipantRoleGrant, workID)
	if err != nil {
		return err
	}
	for _, row := range rows {
		if row.position < 0 || row.position >= len(participants) {
			return fmt.Errorf("worksqlite: grant of unknown participant position %d in work %q", row.position, workID)
		}
		participants[row.position].RoleGrants = append(participants[row.position].RoleGrants, row.grant)
	}
	return nil
}

// attachSnapshots sets the frozen snapshot of every attempt that has one. An attempt written before the snapshot
// existed has no row: it loads with the configuration revision of its work, which is the revision it was sent with,
// no role, no schema and no data layer.
func attachSnapshots(ctx context.Context, q querier, workID, configRevision string, attempts []work.Attempt) error {
	rows, err := queryAll(ctx, q, selectSnapshotsSQL, scanSnapshot, workID)
	if err != nil {
		return err
	}
	byAttempt := make(map[string]work.Snapshot, len(rows))
	for _, r := range rows {
		byAttempt[r.attemptID] = r.snapshot
	}
	for i := range attempts {
		snap, ok := byAttempt[attempts[i].ID]
		if !ok {
			snap = work.Snapshot{ConfigRevision: configRevision}
		}
		attempts[i].Snapshot = snap
	}
	return nil
}

// attachResults sets the result and its evidence of every attempt that has one.
func attachResults(ctx context.Context, q querier, workID string, attempts []work.Attempt) error {
	rows, err := queryAll(ctx, q, selectResultsSQL, scanResult, workID)
	if err != nil {
		return err
	}
	results := make(map[string]*work.Result, len(rows))
	for _, r := range rows {
		res := r.result
		results[r.attemptID] = &res
	}
	evidence, err := queryAll(ctx, q, selectEvidenceSQL, scanEvidence, workID)
	if err != nil {
		return err
	}
	for _, e := range evidence {
		res, ok := results[e.attemptID]
		if !ok {
			return fmt.Errorf("worksqlite: evidence of attempt %q has no result in work %q", e.attemptID, workID)
		}
		res.Evidence = append(res.Evidence, e.value)
	}
	for i := range attempts {
		attempts[i].Result = results[attempts[i].ID]
	}
	return nil
}

// readReceipt returns the stored receipt of the command and whether one exists.
func readReceipt(ctx context.Context, q querier, workID, commandID string) (workstate.Receipt, bool, error) {
	var (
		r       workstate.Receipt
		applied int64
		at      string
	)
	err := q.QueryRowContext(ctx, selectReceiptSQL, workID, commandID).Scan(&r.Fingerprint, &applied,
		&r.Refusal, &r.FirstSeq, &r.LastSeq, &at)
	if errors.Is(err, sql.ErrNoRows) {
		return workstate.Receipt{}, false, nil
	}
	if err != nil {
		return workstate.Receipt{}, false, fmt.Errorf("read receipt of command %q: %w", commandID, err)
	}
	stamp, err := time.Parse(time.RFC3339Nano, at)
	if err != nil {
		return workstate.Receipt{}, false, fmt.Errorf("parse receipt time of command %q: %w", commandID, err)
	}
	r.WorkID = workID
	r.CommandID = commandID
	r.Applied = applied != 0
	r.At = stamp
	return r, true, nil
}

// queryAll runs query and scans every row in order, closing the rows before it returns.
func queryAll[T any](ctx context.Context, q querier, query string, scan func(*sql.Rows) (T, error), args ...any) ([]T, error) {
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("query work rows: %w", err)
	}
	defer rows.Close() //nolint:errcheck // read-only result set, fully read and checked with rows.Err before return
	var out []T
	for rows.Next() {
		v, err := scan(rows)
		if err != nil {
			return nil, fmt.Errorf("scan work row: %w", err)
		}
		out = append(out, v)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read work rows: %w", err)
	}
	return out, nil
}

// dependency is one row of item_dependencies.
type dependency struct {
	itemID    string
	dependsOn string
}

// resultRow is one row of results, keyed by the attempt that owns it.
type resultRow struct {
	attemptID string
	result    work.Result
}

// evidenceRow is one row of result_evidence.
type evidenceRow struct {
	attemptID string
	value     string
}

// scanParticipant reads one participant row.
func scanParticipant(rows *sql.Rows) (work.Participant, error) {
	var p work.Participant
	var kind string
	err := rows.Scan(&p.ID, &p.AgentID, &p.DefaultRole, &kind, &p.InboxCursor)
	p.Kind = work.ParticipantKind(kind)
	return p, err
}

// participantRole is one row of participant_roles.
type participantRole struct {
	position int
	role     string
}

type participantRoleGrant struct {
	position int
	grant    work.RoleGrant
}

// scanParticipantRoleGrant reads one known per-role grant, including a known-empty capability list.
func scanParticipantRoleGrant(rows *sql.Rows) (participantRoleGrant, error) {
	var (
		row           participantRoleGrant
		grantPosition int
		capabilities  string
	)
	if err := rows.Scan(&row.position, &grantPosition, &row.grant.Key, &row.grant.Workspace, &capabilities); err != nil {
		return participantRoleGrant{}, err
	}
	if err := json.Unmarshal([]byte(capabilities), &row.grant.Capabilities); err != nil {
		return participantRoleGrant{}, fmt.Errorf("decode capabilities of role grant %q: %w", row.grant.Key, err)
	}
	if row.grant.Capabilities == nil {
		row.grant.Capabilities = []string{}
	}
	return row, nil
}

// scanParticipantRole reads one participant role row.
func scanParticipantRole(rows *sql.Rows) (participantRole, error) {
	var r participantRole
	err := rows.Scan(&r.position, &r.role)
	return r, err
}

// scanBatchMark reads the mark of the checks of one batch.
func scanBatchMark(rows *sql.Rows) (work.BatchMark, error) {
	var m work.BatchMark
	err := rows.Scan(&m.BatchID, &m.Outcome, &m.Digest, &m.Detail, &m.Seq)
	return m, err
}

// scanWorkRole reads one role policy row.
func scanWorkRole(rows *sql.Rows) (work.RoleSpec, error) {
	var (
		r     work.RoleSpec
		duty  int64
		batch int64
	)
	err := rows.Scan(&r.Key, &r.ReviewBy, &duty, &r.TakeoverBy, &batch, &r.DevelopmentStep)
	r.Duty, r.BatchCheck = duty != 0, batch != 0
	return r, err
}

// snapshotRow is one row of attempt_snapshots, keyed by the attempt that owns it.
type snapshotRow struct {
	attemptID string
	snapshot  work.Snapshot
}

// scanSnapshot reads one snapshot row.
func scanSnapshot(rows *sql.Rows) (snapshotRow, error) {
	var (
		r      snapshotRow
		schema int64
	)
	err := rows.Scan(&r.attemptID, &r.snapshot.ConfigRevision, &r.snapshot.Role, &schema, &r.snapshot.Context,
		&r.snapshot.SchemaKind, &r.snapshot.InboxUpTo, &r.snapshot.ConditionsUpTo, &r.snapshot.EventsUpTo, &r.snapshot.SessionKey, &r.snapshot.ResumeAfter, &r.snapshot.SessionDelta, &r.snapshot.SessionRenewed, &r.snapshot.SessionRevision, &r.snapshot.Development, &r.snapshot.PressureFrom, &r.snapshot.ProjectRead)
	r.snapshot.Schema = schema != 0
	return r, err
}

// scanItem returns the reader of one item row of the work workID. The goal comes from
// item_goals, which the query joins as the last column.
func scanItem(workID string) func(*sql.Rows) (work.Item, error) {
	return func(rows *sql.Rows) (work.Item, error) {
		var (
			it                work.Item
			state, waitReason string
			kind, after, pin  string
			returned          string
		)
		var takeover, renew, coopRetried int64
		err := rows.Scan(&it.ID, &it.AuthorID, &it.LeadID, &it.AssigneeID, &it.AddressedTo, &it.ParentID,
			&it.SourceMessageID, &it.HandoverTo, &state, &waitReason, &it.FailureReason,
			&it.Revision, &it.AcceptedSeq, &it.Generation, &it.Attempts, &it.Role, &it.ReviewOf, &it.FixOf, &it.WaitDetail,
			&kind, &it.RequestMessageID, &it.Continues, &it.Condition, &it.ReconsiderAtMs,
			&it.ObservesItemID, &it.ObserveSinceSeq, &it.ObserveUpToSeq, &it.QueueRole, &it.QueuedAtMs, &after, &takeover, &it.ReviewHeld, &renew,
			&it.ReportOf, &it.AnswerOf, &it.RetriedGeneration, &it.RetriedSeq, &coopRetried, &it.Replaces, &it.MergeOf, &pin, &returned, &it.Goal)
		it.Kind = work.ItemKind(kind)
		it.Takeover = takeover != 0
		it.RenewSession = renew != 0
		it.CooperatorRetried = coopRetried != 0
		it.WorkID = workID
		it.State = work.ItemState(state)
		it.WaitReason = work.WaitReason(waitReason)
		if err != nil {
			return it, err
		}
		it.After, err = decodeAfter(after)
		if err != nil {
			return it, fmt.Errorf("item %q of work %q: %w", it.ID, workID, err)
		}
		if it.Merge, err = decodeMerge(pin); err != nil {
			return it, fmt.Errorf("item %q of work %q: %w", it.ID, workID, err)
		}
		if it.Return, err = decodeReturn(returned); err != nil {
			return it, fmt.Errorf("item %q of work %q: %w", it.ID, workID, err)
		}
		return it, nil
	}
}

// encodeMerge returns the column text of the versions a task combines: a JSON object, and the empty text for any other task.
func encodeMerge(pin *work.ProjectMerge) (string, error) {
	if pin == nil {
		return "", nil
	}
	raw, err := json.Marshal(pin)
	return string(raw), err
}

// decodeMerge reads the column text written by encodeMerge; a text that is no such object is a corrupt row and is refused.
func decodeMerge(text string) (*work.ProjectMerge, error) {
	if text == "" {
		return nil, nil //nolint:nilnil // a task that combines nothing has no pin
	}
	pin := new(work.ProjectMerge)
	if err := json.Unmarshal([]byte(text), pin); err != nil {
		return nil, fmt.Errorf("worksqlite: the versions a task combines are not readable: %w", err)
	}
	return pin, nil
}

// encodeReturn returns the column text of the latest return of a part: a JSON object, and the empty text for a part nobody returned.
func encodeReturn(returned *work.PartReturn) (string, error) {
	if returned == nil {
		return "", nil
	}
	raw, err := json.Marshal(returned)
	return string(raw), err
}

// decodeReturn reads the column text written by encodeReturn; a text that is no such object is a corrupt row and is refused, because the limit
// of the returns is counted from it.
func decodeReturn(text string) (*work.PartReturn, error) {
	if text == "" {
		return nil, nil //nolint:nilnil // nobody returned the part
	}
	returned := new(work.PartReturn)
	if err := json.Unmarshal([]byte(text), returned); err != nil {
		return nil, fmt.Errorf("worksqlite: the return of a part is not readable: %w", err)
	}
	return returned, nil
}

// encodeAfter returns the column text of the pipeline of an item: a JSON array of its ids, and the empty text for none, which
// is what a database written before version 18 holds.
func encodeAfter(after []string) string {
	if len(after) == 0 {
		return ""
	}
	b, err := json.Marshal(after)
	if err != nil { // a slice of strings always encodes
		return ""
	}
	return string(b)
}

// decodeAfter reads the column text written by encodeAfter. The empty text is none (nil, as an item that never followed a
// task); a text that is not a JSON array of strings is a corrupt row and is refused.
func decodeAfter(text string) ([]string, error) {
	if text == "" {
		return nil, nil
	}
	var after []string
	if err := json.Unmarshal([]byte(text), &after); err != nil {
		return nil, fmt.Errorf("worksqlite: pipeline column is not a list of ids: %w", err)
	}
	if len(after) == 0 {
		return nil, nil
	}
	return after, nil
}

// encodeOptions returns the column text of the answers a question offers: a JSON array, and the empty text for none, which is
// what a database written before version 20 holds.
func encodeOptions(options []work.QuestionOption) string {
	if len(options) == 0 {
		return ""
	}
	b, err := json.Marshal(options)
	if err != nil { // a slice of two strings always encodes
		return ""
	}
	return string(b)
}

// decodeOptions reads the column text written by encodeOptions. The empty text is none (nil); a text that is not a JSON array of
// offers is a corrupt row and is refused.
func decodeOptions(text string) ([]work.QuestionOption, error) {
	if text == "" {
		return nil, nil
	}
	var options []work.QuestionOption
	if err := json.Unmarshal([]byte(text), &options); err != nil {
		return nil, fmt.Errorf("worksqlite: options column is not a list of offered answers: %w", err)
	}
	if len(options) == 0 {
		return nil, nil
	}
	return options, nil
}

// encodeServiceParams returns the column text of the values of a service line: a JSON array, or the empty text for none.
func encodeServiceParams(params []work.ServiceParam) string {
	if len(params) == 0 {
		return ""
	}
	b, err := json.Marshal(params)
	if err != nil { // a slice of two strings always encodes
		return ""
	}
	return string(b)
}

// decodeServiceParams reads the column text written by encodeServiceParams. The empty text is none (nil); a text that is not a JSON array
// of values is a corrupt row and is refused.
func decodeServiceParams(text string) ([]work.ServiceParam, error) {
	if text == "" {
		return nil, nil
	}
	var params []work.ServiceParam
	if err := json.Unmarshal([]byte(text), &params); err != nil {
		return nil, fmt.Errorf("worksqlite: service_params column is not a list of service values: %w", err)
	}
	if len(params) == 0 {
		return nil, nil
	}
	return params, nil
}

// scanDependency reads one dependency row.
func scanDependency(rows *sql.Rows) (dependency, error) {
	var d dependency
	err := rows.Scan(&d.itemID, &d.dependsOn)
	return d, err
}

// scanAttempt reads one attempt row.
func scanAttempt(rows *sql.Rows) (work.Attempt, error) {
	var (
		at         work.Attempt
		outcome    string
		stale      int64
		handoff    string
		idle       int64
		reconciled string
	)
	if err := rows.Scan(&at.ID, &at.ItemID, &at.Generation, &at.ExecutionRequestID, &at.ParticipantID, &outcome, &at.RawOutput, &at.StartedAtMs, &stale, &at.FailureReason, &at.RefusalCode, &handoff, &at.Continuation, &at.ContextTokens, &at.OutputTokens, &idle, &reconciled); err != nil {
		return at, err
	}
	at.Outcome = work.AttemptOutcome(outcome)
	at.StaleConditions = stale != 0
	at.IdleLimit, at.ReconciledOutcome = idle != 0, work.AttemptOutcome(reconciled)
	h, err := decodeHandoff(handoff)
	if err != nil {
		return at, fmt.Errorf("attempt %q: %w", at.ID, err)
	}
	at.Handoff = h
	return at, nil
}

// scanResult reads one result row.
func scanResult(rows *sql.Rows) (resultRow, error) {
	var r resultRow
	var delivery sql.NullString
	var toPerson int64
	if err := rows.Scan(&r.attemptID, &r.result.ItemID, &r.result.AttemptID, &r.result.SubmittedBy, &r.result.Text, &r.result.ServiceAction, &delivery, &toPerson); err != nil {
		return r, err
	}
	r.result.ToPerson = toPerson == 1
	if delivery.Valid {
		if err := json.Unmarshal([]byte(delivery.String), &r.result.Delivery); err != nil {
			return r, fmt.Errorf("decode project delivery of attempt %q: %w", r.attemptID, err)
		}
	}
	return r, nil
}

// scanEvidence reads one evidence row.
func scanEvidence(rows *sql.Rows) (evidenceRow, error) {
	var e evidenceRow
	err := rows.Scan(&e.attemptID, &e.value)
	return e, err
}

// scanMessage reads one message row.
func scanMessage(rows *sql.Rows) (work.Message, error) {
	var (
		m     work.Message
		needs int64
		reply string
	)
	err := rows.Scan(&m.ID, &m.AuthorID, &m.AddressedTo, &m.ReplyToQuestionID, &m.Text, &m.ItemID, &m.Seq, &needs, &reply, &m.SourceSheetID)
	m.NeedsClarification = needs != 0
	if err == nil && reply != "" {
		var rc work.ReplyContext
		if err := json.Unmarshal([]byte(reply), &rc); err != nil {
			return m, fmt.Errorf("decode reply context of message %q: %w", m.ID, err)
		}
		m.Reply = &rc
	}
	return m, err
}

// scanFile reads one file row.
func scanFile(rows *sql.Rows) (work.MessageFile, error) {
	var (
		f     work.MessageFile
		state string
	)
	err := rows.Scan(&f.ID, &f.MessageID, &f.Name, &f.ContentType, &f.Bytes, &f.SHA256, &state, &f.Reason, &f.Of, &f.VoiceDurationMs, &f.VoiceOwn)
	f.State = work.FileState(state)
	return f, err
}

// scanOutFile reads one outbound file row.
func scanOutFile(rows *sql.Rows) (work.OutFile, error) {
	var (
		f           work.OutFile
		kind, state string
	)
	err := rows.Scan(&f.ID, &kind, &f.TextID, &f.Ordinal, &f.Name, &f.ContentType, &f.Bytes, &f.SHA256, &f.SourceID, &state, &f.Reason)
	f.TextKind, f.State = work.OutTextKind(kind), work.OutFileState(state)
	return f, err
}

// scanQuestion reads one question row.
func scanQuestion(rows *sql.Rows) (work.Question, error) {
	var (
		q        work.Question
		toPerson int64
		choice   int64
		options  string
		params   string
	)
	err := rows.Scan(&q.ID, &q.ItemID, &q.AskedBy, &q.Text, &q.AnswerMessageID, &q.AddressedTo, &toPerson, &q.Seq, &q.AskedAtMs, &options, &q.AnsweredSeq, &q.Sheet,
		&choice, &q.ServiceAction, &params)
	if err != nil {
		return q, err
	}
	q.ToPerson, q.Choice = toPerson != 0, choice != 0
	if q.Options, err = decodeOptions(options); err != nil {
		return q, err
	}
	q.ServiceParams, err = decodeServiceParams(params)
	return q, err
}

// scanPeerMessage reads one peer message row.
func scanPeerMessage(rows *sql.Rows) (work.PeerMessage, error) {
	var (
		m      work.PeerMessage
		kind   string
		params string
	)
	err := rows.Scan(&m.ID, &m.From, &m.To, &kind, &m.Text, &m.ItemID, &m.ReplyTo, &m.QuestionID, &m.Seq, &m.ForAnswer, &m.ServiceAction, &params)
	if err != nil {
		return m, err
	}
	m.Kind = work.PeerMessageKind(kind)
	m.ServiceParams, err = decodeServiceParams(params)
	return m, err
}

// scanCondition reads one condition row.
func scanCondition(rows *sql.Rows) (work.Condition, error) {
	var c work.Condition
	err := rows.Scan(&c.ID, &c.RootItemID, &c.MessageID, &c.Interpretation, &c.AuthorID, &c.Seq, &c.ExecutionRequestID)
	return c, err
}

// scanSignal reads one signal row.
func scanSignal(rows *sql.Rows) (work.Signal, error) {
	var (
		g    work.Signal
		kind string
	)
	err := rows.Scan(&g.ID, &kind, &g.ItemID, &g.BasisSeq, &g.To, &g.Detail, &g.Seq)
	g.Kind = work.SignalKind(kind)
	return g, err
}

// readHold reads the hold of the whole work, nil when none stands.
func readHold(ctx context.Context, q querier, workID string) (*work.WorkHold, error) {
	var h work.WorkHold
	err := q.QueryRowContext(ctx, selectHoldSQL, workID).Scan(&h.Reason, &h.UntilMs, &h.Seq)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil //nolint:nilnil // no hold is the nil hold of the state
	}
	if err != nil {
		return nil, fmt.Errorf("read hold of work %q: %w", workID, err)
	}
	return &h, nil
}

// readStatus reads the last status of the work, nil when the work has none.
func readStatus(ctx context.Context, q querier, workID string) (*work.WorkStatus, error) {
	var st work.WorkStatus
	err := q.QueryRowContext(ctx, selectStatusSQL, workID).Scan(&st.Version, &st.Text, &st.BasisSeq, &st.AuthorID, &st.AtMs)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil //nolint:nilnil // no status is the nil status of the state
	}
	if err != nil {
		return nil, fmt.Errorf("read status of work %q: %w", workID, err)
	}
	return &st, nil
}

// scanDecision reads one entry of the journal of decisions.
func scanDecision(rows *sql.Rows) (work.Decision, error) {
	var (
		d                  work.Decision
		roots              string
		inherited, removed int64
	)
	if err := rows.Scan(&d.ID, &d.Text, &d.SourceMessageID, &d.AtMs, &inherited, &removed, &d.RemovedAtMs, &d.Kind, &d.Key, &d.Basis, &d.Quote, &d.SourceWorkID, &d.SourceTitle, &d.OwnerID, &roots, &d.RemovedBy); err != nil {
		return work.Decision{}, fmt.Errorf("scan decision: %w", err)
	}
	d.Inherited, d.Removed = inherited != 0, removed != 0
	if roots != "[]" {
		if err := json.Unmarshal([]byte(roots), &d.Roots); err != nil {
			return work.Decision{}, fmt.Errorf("read condition roots: %w", err)
		}
	}
	if d.Kind != "" && (d.Kind != work.KindDoneWhen || d.Key != work.ProjectConditionKey(d.Basis, d.Text) || d.OwnerID == "" || d.SourceWorkID == "" ||
		(d.Basis != work.BasisOwner && d.Basis != work.BasisCheck) || !work.ValidDecisionText(d.Text) || len(d.Quote) > 300 || len(d.SourceTitle) > 120 ||
		d.Removed != (d.RemovedBy != "") || d.Removed && d.RemovedBy != work.RemovedByOwner && d.RemovedBy != work.RemovedByLimit) {
		return work.Decision{}, errors.New("invalid stored project condition")
	}
	return d, nil
}

// readContinuation reads the continuation of the work, nil when it continues nothing.
func readContinuation(ctx context.Context, q querier, workID string) (*work.Continuation, error) {
	var k work.Continuation
	err := q.QueryRowContext(ctx, selectContinuationSQL, workID).Scan(&k.SourceWorkID, &k.SourceTitle, &k.NoteDigest, &k.BranchRef, &k.BaseCommit, &k.AttachedAtMs, &k.Text)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil //nolint:nilnil // no continuation is the nil continuation of the state
	}
	if err != nil {
		return nil, fmt.Errorf("read continuation of work %q: %w", workID, err)
	}
	return &k, nil
}

// readResource reads the resource of the work, nil when the work has none.
func readResource(ctx context.Context, q querier, workID string) (*work.Resource, error) {
	var (
		r                        work.Resource
		state                    string
		repoDev, repoIno, dirDev int64
		dirIno                   int64
		auto                     int
		result                   string
	)
	f := &r.Facts
	err := q.QueryRowContext(ctx, selectResourceSQL, workID).Scan(&r.Kind, &r.Generation, &state, &f.Path, &f.GitDir, &f.Branch, &f.BaseCommit,
		&repoDev, &repoIno, &dirDev, &dirIno, &r.Blocked, &r.Last.ID, &r.Last.Kind, &r.Last.Outcome, &r.Last.Reason, &auto, &result)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil //nolint:nilnil // no resource is the nil resource of the state
	}
	if err != nil {
		return nil, fmt.Errorf("read resource of work %q: %w", workID, err)
	}
	r.State = work.ResourceState(state)
	f.RepoDev, f.RepoIno, f.DirDev, f.DirIno = bitsOf(repoDev), bitsOf(repoIno), bitsOf(dirDev), bitsOf(dirIno)
	r.AutoRelease = auto != 0
	if result != "" {
		if err := json.Unmarshal([]byte(result), &r.Result); err != nil {
			return nil, fmt.Errorf("read the result of work %q: %w", workID, err)
		}
	}
	return &r, nil
}

// readProgress reads the progress of the cooperator, nil when the work has none.
func readProgress(ctx context.Context, q querier, workID string) (*work.CoopProgress, error) {
	var (
		p           work.CoopProgress
		paused      int64
		escalated   int64
		ownerPaused int64
		kinds       string
	)
	err := q.QueryRowContext(ctx, selectProgressSQL, workID).Scan(&p.Idle, &paused, &kinds, &p.LastAttempt, &p.MovedSeq, &p.ReviewItem, &p.ReviewPrep, &escalated, &ownerPaused)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil //nolint:nilnil // no progress is the nil progress of the state
	}
	if err != nil {
		return nil, fmt.Errorf("read progress of work %q: %w", workID, err)
	}
	p.Paused = paused != 0
	p.Escalated = escalated != 0
	p.OwnerPaused = ownerPaused != 0
	for k := range strings.SplitSeq(kinds, ",") {
		if k != "" {
			p.Kinds = append(p.Kinds, work.SignalKind(k))
		}
	}
	return &p, nil
}
