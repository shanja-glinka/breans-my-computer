package claudesession

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
)

const (
	// maxJournalDepth bounds the parent chain along which a queued input is resolved to its turn.
	maxJournalDepth = 1000
	// maxRecoveryJournalBytes bounds a read-only recovery scan.
	maxRecoveryJournalBytes = 32 << 20
	// projectsDirName is the directory of the session journals under the Claude Code config directory.
	projectsDirName = "projects"
	// configDirEnv is the environment key of the Claude Code config directory.
	configDirEnv = "CLAUDE_CONFIG_DIR"
)

// journalRecord is one line of a session journal, reduced to what the user inputs need.
type journalRecord struct {
	Type       string          `json:"type"`
	SessionID  string          `json:"sessionId"`
	UUID       string          `json:"uuid"`
	ParentUUID string          `json:"parentUuid"`
	PromptID   string          `json:"promptId"`
	TurnKey    string          `json:"turnAttributionKey"`
	Message    json.RawMessage `json:"message"`
	Attachment json.RawMessage `json:"attachment"`
	IsMeta     bool            `json:"isMeta"`
	Sidechain  bool            `json:"isSidechain"`
}

// journalAttachment is the attachment of a queued input: source_uuid is the client id of the input.
type journalAttachment struct {
	Type       string `json:"type"`
	SourceUUID string `json:"source_uuid"`
}

// journalInput is one user input found in a journal, with the turn it belongs to.
type journalInput struct {
	uuid string
	turn string
}

type journalTurn struct {
	prompt    string
	lastInput int
	lastEnd   int
	ambiguous bool
}

// UserMessages lists the user inputs of a thread that carry a client id, in journal order, each with its turn and the turn's
// status. The list comes from the session journal Claude Code keeps on disk, so it survives the process; a turn that runs in this
// server is inProgress. [ports.ErrThreadNotFound] when the journal is absent or has no entry for the requested session.
func (s *server) UserMessages(ctx context.Context, threadID string) ([]ports.ThreadUserMessage, error) {
	if err := s.open(); err != nil {
		return nil, err
	}
	if !safeID(threadID) {
		return nil, errors.New("claude thread id is invalid")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	var cwd, active string
	if t := s.find(threadID); t != nil {
		cwd = t.journalCwd()
		active = t.activeTurnID()
	}
	msgs, err := s.readUserJournal(cwd, threadID)
	if err != nil {
		return nil, err
	}
	if active != "" {
		for i := range msgs {
			if msgs[i].TurnID == active {
				msgs[i].TurnStatus = "inProgress"
			}
		}
	}
	return msgs, nil
}

// ReadInputHistory reads a thread's journal using the trusted cwd saved by the host, without attaching to the thread.
func (s *server) ReadInputHistory(ctx context.Context, threadID, cwd string) ([]ports.ThreadUserMessage, error) {
	if !safeID(threadID) || !filepath.IsAbs(cwd) {
		return nil, errors.New("invalid claude history identity")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	journal, err := s.openJournal(cwd, threadID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = journal.Close() }()
	raw, err := io.ReadAll(io.LimitReader(journal, maxRecoveryJournalBytes+1))
	if err != nil || len(raw) > maxRecoveryJournalBytes {
		return nil, errors.New("claude session journal is unreadable or exceeds the recovery limit")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	messages, err := decodeUserJournal(raw, threadID)
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	return messages, err
}

// workingDir returns the effective working directory of the CLI, including when both specs omit it.
func (s *server) workingDir(spec ports.ThreadSpec) string {
	if spec.Cwd != "" {
		return spec.Cwd
	}
	if s.dir != "" {
		return s.dir
	}
	return "."
}

func (s *server) readUserJournal(cwd, id string) ([]ports.ThreadUserMessage, error) {
	journal, err := s.openJournal(cwd, id)
	if err != nil {
		return nil, err
	}
	defer func() { _ = journal.Close() }()
	raw, err := io.ReadAll(journal)
	if err != nil {
		return nil, errors.New("claude session journal is unreadable")
	}
	return decodeUserJournal(raw, id)
}

func decodeUserJournal(raw []byte, id string) ([]ports.ThreadUserMessage, error) {
	recs, owned := readJournalRecords(raw, id)
	if !owned {
		return nil, errResumeMissing
	}
	return parseJournal(recs), nil
}

func (s *server) openJournal(cwd, id string) (*os.File, error) {
	path, err := s.journalPath(cwd, id)
	if err != nil {
		return nil, err
	}
	// Refuse directories and special files before opening them. For a regular file, Open checks read access.
	info, err := os.Stat(path)
	if err != nil {
		return nil, journalLookupError(err)
	}
	if !info.Mode().IsRegular() {
		return nil, errors.New("claude session journal is not a regular file")
	}
	f, err := os.Open(path) //nolint:gosec // G304: the journal names a validated thread ID under the configured Claude directory.
	if err != nil {
		return nil, journalLookupError(err)
	}
	return f, nil
}

func journalLookupError(err error) error {
	if errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("%w: claude session journal", ports.ErrThreadNotFound)
	}
	return errors.New("claude session journal is unreadable")
}

// journalPath returns the journal of thread id. With the working directory of the thread it is the one under that directory's
// escaped name; without it, the one journal of the id under any project directory.
func (s *server) journalPath(cwd, id string) (string, error) {
	projects, err := s.projectsDir()
	if err != nil {
		return "", err
	}
	if cwd != "" {
		absolute, err := filepath.Abs(cwd)
		if err != nil {
			return "", errors.New("claude working directory is unreadable")
		}
		resolved, err := filepath.EvalSymlinks(absolute)
		if err != nil {
			return "", errors.New("claude working directory is unreadable")
		}
		return filepath.Join(projects, escapeCwd(resolved), id+".jsonl"), nil
	}
	entries, err := os.ReadDir(projects)
	if errors.Is(err, fs.ErrNotExist) {
		return "", fmt.Errorf("%w: claude session journal", ports.ErrThreadNotFound)
	}
	if err != nil {
		return "", errors.New("claude projects directory is unreadable")
	}
	found := ""
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		p := filepath.Join(projects, e.Name(), id+".jsonl")
		if _, err := os.Stat(p); errors.Is(err, fs.ErrNotExist) {
			continue
		} else if err != nil {
			return "", journalLookupError(err)
		}
		if found != "" {
			return "", errors.New("claude session journal is ambiguous")
		}
		found = p
	}
	if found == "" {
		return "", fmt.Errorf("%w: claude session journal", ports.ErrThreadNotFound)
	}
	return found, nil
}

// projectsDir returns the directory of the session journals: the projects directory of CLAUDE_CONFIG_DIR, or of HOME/.claude.
func (s *server) projectsDir() (string, error) {
	// The bind mount inside a systemd unit is invisible to the host.
	if s.loginBind == "claude" && len(s.journals) == 1 {
		return s.journals[0], nil
	}
	if dir := envValue(s.env, configDirEnv); dir != "" {
		return filepath.Join(dir, projectsDirName), nil
	}
	home := envValue(s.env, "HOME")
	if home == "" {
		return "", errors.New("claude config directory is unknown")
	}
	return filepath.Join(home, ".claude", projectsDirName), nil
}

// envValue returns the value of key in env; the last entry wins, as in a started process.
func envValue(env []string, key string) string {
	value := ""
	for _, kv := range env {
		if v, ok := strings.CutPrefix(kv, key+"="); ok {
			value = v
		}
	}
	return value
}

// escapeCwd turns a directory into the name Claude Code gives its journal directory: each character that is not an ASCII letter or
// digit becomes a hyphen, one per UTF-16 code unit, as the JavaScript original does.
func escapeCwd(path string) string {
	var b strings.Builder
	for _, r := range path {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
			b.WriteRune(r)
		case r > 0xFFFF:
			b.WriteString("--")
		default:
			b.WriteByte('-')
		}
	}
	return b.String()
}

// readJournalRecords accepts records from the requested session and unlabelled records such as queued attachments. A matching
// session ID must appear somewhere in the journal before the records can be used as evidence.
func readJournalRecords(raw []byte, id string) ([]journalRecord, bool) {
	var recs []journalRecord
	var owned bool
	for line := range bytes.SplitSeq(raw, []byte{'\n'}) {
		var rec journalRecord
		if json.Unmarshal(line, &rec) != nil {
			continue
		}
		if rec.SessionID != "" {
			if rec.SessionID != id {
				continue
			}
			owned = true
		}
		if rec.Type != "" {
			recs = append(recs, rec)
		}
	}
	return recs, owned
}

// parseJournal preserves delivery evidence even when its turn is unknown. Completion must follow the turn's last input and
// precede the next opening input, with a matching prompt and no conflicting turn attribution.
func parseJournal(recs []journalRecord) []ports.ThreadUserMessage {
	byUUID, promptTurn := indexJournal(recs)
	turns := make(map[string]*journalTurn)
	var inputs []journalInput
	var current string
	for i, rec := range recs {
		switch {
		case isTurnInput(rec):
			current = rec.TurnKey
			inputs = append(inputs, journalInput{uuid: rec.UUID, turn: current})
			if current != "" {
				_, repeated := turns[current]
				turns[current] = &journalTurn{prompt: rec.PromptID, lastInput: i, lastEnd: -1, ambiguous: repeated}
			}
		case rec.Type == "attachment":
			att, ok := attachmentOf(rec)
			if !ok || att.Type != "queued_command" || att.SourceUUID == "" {
				continue
			}
			turn := resolveTurn(recs, byUUID, promptTurn, rec.ParentUUID, i)
			if turn == "" {
				turn = promptTurn[rec.PromptID]
			}
			if v := turns[turn]; v != nil {
				v.lastInput = i
			} else {
				turn = ""
			}
			inputs = append(inputs, journalInput{uuid: att.SourceUUID, turn: turn})
		case rec.Type == "assistant":
			v := turns[current]
			if v == nil || rec.PromptID == "" || rec.PromptID != v.prompt || rec.IsMeta || rec.Sidechain ||
				stopReason(rec) != "end_turn" || rec.TurnKey != "" && rec.TurnKey != current {
				continue
			}
			if parentTurn := resolveTurn(recs, byUUID, promptTurn, rec.ParentUUID, i); parentTurn != "" && parentTurn != current {
				continue
			}
			v.lastEnd = i
		}
	}
	out := make([]ports.ThreadUserMessage, 0, len(inputs))
	seen := make(map[string]bool, len(inputs))
	for _, in := range inputs {
		if seen[in.uuid] {
			continue
		}
		seen[in.uuid] = true
		status := "failed"
		if v := turns[in.turn]; v != nil && !v.ambiguous && v.lastEnd > v.lastInput {
			status = "completed"
		}
		out = append(out, ports.ThreadUserMessage{ClientMessageID: in.uuid, TurnID: in.turn, TurnStatus: status})
	}
	return out
}

// indexJournal indexes parents and only associates a prompt ID with a turn when that ID is unique to one turn.
func indexJournal(recs []journalRecord) (byUUID map[string]int, promptTurn map[string]string) {
	byUUID = make(map[string]int, len(recs))
	promptTurn = make(map[string]string)
	for i, rec := range recs {
		if _, seen := byUUID[rec.UUID]; rec.UUID != "" && !seen {
			byUUID[rec.UUID] = i
		}
		if !isTurnInput(rec) || rec.TurnKey == "" || rec.PromptID == "" {
			continue
		}
		if turn, ok := promptTurn[rec.PromptID]; !ok {
			promptTurn[rec.PromptID] = rec.TurnKey
		} else if turn != rec.TurnKey {
			promptTurn[rec.PromptID] = ""
		}
	}
	return byUUID, promptTurn
}

// isTurnInput recognizes an opening user entry by its content and turn key, or by its prompt ID when the key is absent.
func isTurnInput(rec journalRecord) bool {
	return rec.Type == "user" && rec.UUID != "" && !rec.IsMeta && !rec.Sidechain &&
		(rec.UUID == rec.TurnKey || rec.TurnKey == "" && rec.PromptID != "") && hasUserContent(rec.Message)
}

// resolveTurn returns the turn of the record uuid: its own turn key, or the turn of its prompt, or else that of its parent. ""
// when the chain does not reach a known turn.
func resolveTurn(recs []journalRecord, byUUID map[string]int, promptTurn map[string]string, uuid string, before int) string {
	for range maxJournalDepth {
		i, ok := byUUID[uuid]
		if !ok || i >= before {
			return ""
		}
		rec := recs[i]
		if rec.TurnKey != "" {
			return rec.TurnKey
		}
		if turn := promptTurn[rec.PromptID]; turn != "" {
			return turn
		}
		if rec.ParentUUID == "" {
			return ""
		}
		uuid = rec.ParentUUID
		before = i
	}
	return ""
}

// attachmentOf decodes the attachment of a record.
func attachmentOf(rec journalRecord) (journalAttachment, bool) {
	var att journalAttachment
	if len(rec.Attachment) == 0 || json.Unmarshal(rec.Attachment, &att) != nil {
		return journalAttachment{}, false
	}
	return att, true
}

// stopReason returns the stop reason of an assistant record, or "".
func stopReason(rec journalRecord) string {
	if rec.Type != "assistant" {
		return ""
	}
	var m struct {
		StopReason string `json:"stop_reason"`
	}
	if len(rec.Message) == 0 || json.Unmarshal(rec.Message, &m) != nil {
		return ""
	}
	return m.StopReason
}

// hasUserContent reports a message containing text or an image.
func hasUserContent(message json.RawMessage) bool {
	var m struct {
		Content json.RawMessage `json:"content"`
	}
	if len(message) == 0 || json.Unmarshal(message, &m) != nil {
		return false
	}
	var s string
	if json.Unmarshal(m.Content, &s) == nil {
		return s != ""
	}
	var blocks []outBlock
	if json.Unmarshal(m.Content, &blocks) != nil {
		return false
	}
	for _, b := range blocks {
		if b.Type == "image" || b.Type == "text" && b.Text != "" {
			return true
		}
	}
	return false
}
