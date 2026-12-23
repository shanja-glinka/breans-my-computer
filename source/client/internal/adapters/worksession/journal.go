package worksession

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/clisupport"

	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
)

// Journal formats: the session journal a CLI writes (concept 09 §18). The
// host reads them to learn when the agent finished a turn and what it
// answered to a message typed from the chat; it never writes them.
const (
	// FormatCodex is the rollout journal of Codex:
	// $CODEX_HOME/sessions/YYYY/MM/DD/rollout-<time>-<id>.jsonl.
	FormatCodex = "codex"
	// FormatClaude is the session journal of Claude Code:
	// $CLAUDE_CONFIG_DIR/projects/<slug of the folder>/<id>.jsonl.
	FormatClaude = "claude"
)

// FakeVersion is the CLI version a fake host announces; its fake agent
// writes both journal formats exactly as the pinned CLIs do.
const FakeVersion = "fake"

// JournalSupported reports whether the journal of executor written by CLI
// version is a verified format: the versions whose journals were recorded
// and checked (fixtures in testdata, recorded with these CLIs against a
// synthetic endpoint, 5 Oct 2026) — Codex 0.159.2 and 0.160.x (recorded with
// 0.160.0; a resume by 0.160 keeps the format of 0.159.2), Claude Code
// 2.1.285 and 2.1.289. IMPL-055 adds Codex 0.161.0 and Claude Code 2.1.293
// from start/resume journals recorded against synthetic endpoints on 8 Oct;
// IMPL-072-2 moves the list to the registry (clisupport, D-152) and adds
// Claude Code 2.1.325/2.1.326 and Codex 0.168.0/0.169.0; the Claude journals
// of these versions also carry api-request* entries that the parser skips.
// D-172 item 3: a version inside the supported range of the registry is read
// by the same parser too (it takes only the exact entry types it knows and
// skips the rest); the evidence of a turn's runtime stays tied to the checked
// versions, so a changed format of a newer version loses evidence, not truth.
// The version is the one the journal itself records
// ([JournalVersion]), not the one of the binary that started the session.
// A version outside the range and the listed formats is not guessed: the chat
// route to its session is refused, never degraded. The fake version is
// supported for both.
func JournalSupported(executor, version string) bool {
	if version == FakeVersion {
		return executor == FormatCodex || executor == FormatClaude
	}
	if executor != FormatCodex && executor != FormatClaude {
		return false
	}
	return clisupport.JournalReadable(executor, version)
}

// journalTail bounds how much of a journal [JournalVersion] reads from its end.
const journalTail = 256 << 10

// JournalVersion is the CLI version a journal records: Codex writes it once,
// in the session_meta line that opens a rollout (a resume by a newer Codex
// adds no version); Claude Code writes it on every entry, so the last one
// counts. "" when the journal records none.
func JournalVersion(executor, path string) string {
	if executor == FormatCodex {
		meta, _ := codexMeta(path)
		return meta.CLIVersion
	}
	f, err := os.Open(path) //nolint:gosec // a journal file found under the host's own journal tree
	if err != nil {
		return ""
	}
	defer f.Close() //nolint:errcheck // read-only
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return ""
	}
	start := max(info.Size()-journalTail, 0)
	buf := make([]byte, info.Size()-start)
	if _, err := f.ReadAt(buf, start); err != nil && !errors.Is(err, io.EOF) {
		return ""
	}
	for _, line := range slices.Backward(bytes.Split(buf, []byte{'\n'})) {
		var entry struct {
			Version string `json:"version"`
		}
		if json.Unmarshal(line, &entry) == nil && entry.Version != "" {
			return entry.Version
		}
	}
	return ""
}

// JournalDir is the subdirectory of a CLI's home that holds its session
// journals: sessions for Codex, projects for Claude; "" for another executor.
func JournalDir(executor string) string {
	switch executor {
	case FormatCodex:
		return "sessions"
	case FormatClaude:
		return "projects"
	}
	return ""
}

// ErrJournalMissing reports that no journal of the native session exists.
var ErrJournalMissing = errors.New("session journal not found")

// FindJournal returns the journal file of the native session id under root
// (the JournalDir of a CLI home). A link or a non-regular file is refused.
func FindJournal(executor, root, nativeID string) (string, error) {
	if !validNative(nativeID) {
		return "", ErrJournalMissing
	}
	var pattern string
	switch executor {
	case FormatCodex:
		pattern = filepath.Join(root, "*", "*", "*", "rollout-*-"+nativeID+".jsonl")
	case FormatClaude:
		pattern = filepath.Join(root, "*", nativeID+".jsonl")
	default:
		return "", ErrJournalMissing
	}
	matches, err := filepath.Glob(pattern)
	if err != nil {
		return "", err
	}
	sort.Strings(matches)
	for _, m := range matches {
		if info, err := os.Lstat(m); err == nil && info.Mode().IsRegular() {
			return m, nil
		}
	}
	return "", ErrJournalMissing
}

// validNative is the shape of a native id in a file name: a UUID.
func validNative(id string) bool {
	if len(id) < 8 || len(id) > 64 || id[0] == '-' {
		return false
	}
	for _, r := range id {
		if (r < '0' || r > '9') && (r < 'a' || r > 'f') && (r < 'A' || r > 'F') && r != '-' {
			return false
		}
	}
	return true
}

// DiscoverCodex finds the rollout of a new Codex session: the newest journal
// under root whose session started (its session_meta timestamp) in the folder
// dir no earlier than since and whose id is not in taken.
// Codex chooses the id itself and writes the rollout with its first turn, so
// an older session of the same folder that is still being written is never
// taken for the new one.
func DiscoverCodex(root, dir string, since time.Time, taken map[string]bool) (id, path string) {
	matches, _ := filepath.Glob(filepath.Join(root, "*", "*", "*", "rollout-*.jsonl"))
	sort.Sort(sort.Reverse(sort.StringSlice(matches)))
	for _, m := range matches {
		info, err := os.Lstat(m)
		if err != nil || !info.Mode().IsRegular() || info.ModTime().Before(since) {
			continue
		}
		meta, ok := codexMeta(m)
		if !ok || meta.ID == "" || taken[meta.ID] || filepath.Clean(meta.Cwd) != filepath.Clean(dir) {
			continue
		}
		if started, err := time.Parse(time.RFC3339Nano, meta.Timestamp); err != nil || started.Before(since) {
			continue
		}
		return meta.ID, m
	}
	return "", ""
}

type codexSessionMeta struct {
	ID         string `json:"id"`
	Cwd        string `json:"cwd"`
	Timestamp  string `json:"timestamp"`
	CLIVersion string `json:"cli_version"`
}

// codexMeta reads the session_meta line that opens a rollout.
func codexMeta(path string) (codexSessionMeta, bool) {
	f, err := os.Open(path) //nolint:gosec // a journal file found under the host's own journal tree
	if err != nil {
		return codexSessionMeta{}, false
	}
	defer f.Close() //nolint:errcheck // read-only
	r := bufio.NewReaderSize(f, 64<<10)
	line, err := r.ReadBytes('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return codexSessionMeta{}, false
	}
	var head struct {
		Type    string           `json:"type"`
		Payload codexSessionMeta `json:"payload"`
	}
	if json.Unmarshal(line, &head) != nil || head.Type != "session_meta" {
		return codexSessionMeta{}, false
	}
	return head.Payload, true
}

// MaxJournalRead bounds the bytes one [Tracker.Read] parses.
const MaxJournalRead = 8 << 20

// maxJournalLine bounds one journal line; a longer line is skipped whole.
const maxJournalLine = 4 << 20

// Tracker reads one journal incrementally: complete lines only, from the
// last offset, and keeps the turns that started since. It is not safe for
// concurrent use.
type Tracker struct {
	Executor string
	Path     string
	offset   int64
	turns    []ports.SessionTurn
	parser   lineParser
	// version is the CLI version the lines read so far record.
	version string
}

// lineParser applies one journal line to the turns of a tracker.
type lineParser interface {
	apply(t *Tracker, line []byte)
}

// NewTracker starts reading path of the executor's format at offset.
func NewTracker(executor, path string, offset int64) (*Tracker, error) {
	t := &Tracker{Executor: executor, Path: path, offset: offset}
	switch executor {
	case FormatCodex:
		parser := &codexParser{}
		seedCodexSettings(t, parser, offset)
		t.parser = parser
	case FormatClaude:
		t.parser = &claudeParser{}
	default:
		return nil, ErrInvalid
	}
	return t, nil
}

// Turns are the turns that started after the tracker's first offset, oldest first.
func (t *Tracker) Turns() []ports.SessionTurn { return t.turns }

// Offset is the first byte not read yet; a partial last line is read again
// once it is complete.
func (t *Tracker) Offset() int64 { return t.offset }

// Version is the CLI version the lines read so far record ("" when none).
func (t *Tracker) Version() string { return t.version }

// Open reports whether the last turn has not finished yet.
func (t *Tracker) Open() bool {
	return len(t.turns) > 0 && !t.turns[len(t.turns)-1].Done
}

// Read parses the complete lines written since the last call (at most
// [MaxJournalRead] bytes) and reports whether anything new was read. A
// missing file reads nothing.
func (t *Tracker) Read() (bool, error) {
	f, err := os.Open(t.Path)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	defer f.Close() //nolint:errcheck // read-only
	info, err := f.Stat()
	if err != nil {
		return false, err
	}
	if !info.Mode().IsRegular() {
		return false, ErrInvalid
	}
	if info.Size() < t.offset {
		// The journal was replaced: nothing older is trusted again.
		t.forgetRuntime()
		t.offset = info.Size()
		return false, nil
	}
	if info.Size() == t.offset {
		return false, nil
	}
	if _, err := f.Seek(t.offset, io.SeekStart); err != nil {
		return false, err
	}
	buf := make([]byte, min(info.Size()-t.offset, MaxJournalRead))
	n, err := io.ReadFull(f, buf)
	if err != nil && !errors.Is(err, io.ErrUnexpectedEOF) {
		return false, err
	}
	buf = buf[:n]
	end := bytes.LastIndexByte(buf, '\n')
	if end < 0 {
		if int64(n) >= maxJournalLine {
			// A line longer than the bound is skipped whole.
			t.offset += int64(n)
			t.forgetRuntime()
			return true, nil
		}
		return false, nil
	}
	for line := range bytes.SplitSeq(buf[:end], []byte{'\n'}) {
		if len(line) > 0 && len(line) <= maxJournalLine {
			t.parser.apply(t, line)
		} else if len(line) > maxJournalLine {
			t.forgetRuntime()
		}
	}
	t.offset += int64(end + 1)
	return true, nil
}

// start opens a new turn.
func (t *Tracker) start(turn ports.SessionTurn) {
	t.turns = append(t.turns, turn)
	// Only the recent turns matter to a queue of chat messages.
	if len(t.turns) > 64 {
		t.turns = append([]ports.SessionTurn{}, t.turns[len(t.turns)-64:]...)
	}
}

// last is the open turn, or nil.
func (t *Tracker) last() *ports.SessionTurn {
	if len(t.turns) == 0 {
		return nil
	}
	return &t.turns[len(t.turns)-1]
}

// AbortOpen marks the open turn as interrupted: Claude Code records no end
// when Esc cancels a turn before its first answer, so the caller does this
// only when the screen shows the CLI idle at its prompt and the journal has
// not changed for a while.
func (t *Tracker) AbortOpen() {
	if last := t.last(); last != nil && !last.Done {
		last.Done, last.Aborted = true, true
	}
}

// SameMessage reports whether a journal's user text is the message typed:
// both trimmed, line endings unified.
func SameMessage(recorded, typed string) bool {
	norm := func(s string) string {
		return strings.TrimSpace(strings.ReplaceAll(s, "\r\n", "\n"))
	}
	return norm(recorded) == norm(typed)
}

// Journals implements [ports.SessionJournals] over the functions of this file.
type Journals struct{}

var (
	_ ports.SessionJournals = Journals{}
	_ ports.JournalTracker  = (*Tracker)(nil)
)

// Supported implements [ports.SessionJournals].
func (Journals) Supported(executor, version string) bool { return JournalSupported(executor, version) }

// Dir implements [ports.SessionJournals].
func (Journals) Dir(executor string) string { return JournalDir(executor) }

// Find implements [ports.SessionJournals].
func (Journals) Find(executor, root, nativeID string) (string, error) {
	return FindJournal(executor, root, nativeID)
}

// Discover implements [ports.SessionJournals]: only Codex names its
// sessions itself.
func (Journals) Discover(executor, root, dir string, since time.Time, taken map[string]bool) (nativeID, path string) {
	if executor != FormatCodex {
		return "", ""
	}
	return DiscoverCodex(root, dir, since, taken)
}

// Version implements [ports.SessionJournals].
func (Journals) Version(executor, path string) string { return JournalVersion(executor, path) }

// Track implements [ports.SessionJournals].
func (Journals) Track(executor, path string, offset int64) (ports.JournalTracker, error) {
	return NewTracker(executor, path, offset)
}
