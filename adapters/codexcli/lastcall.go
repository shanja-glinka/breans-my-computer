package codexcli

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"

	orch "github.com/shanja-glinka/agent-threads/services/main/internal/domain/orchestration"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
)

// rolloutTail is how much of the end of a rollout lastCall reads: the records of the last call follow the last answer, so the end of the file holds
// them unless the turn wrote megabytes after its answer.
const rolloutTail = 4 << 20

// threadIDPattern is the form of a Codex thread id that may name a rollout file; any other value is never looked for.
var threadIDPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9-]{0,127}$`)

// callUsage is the usage of one call to the model, or of a turn, as the rollout of Codex 0.169 writes it.
type callUsage struct {
	InputTokens       int64 `json:"input_tokens"`
	CachedInputTokens int64 `json:"cached_input_tokens"`
	OutputTokens      int64 `json:"output_tokens"`
}

// rolloutRecord is a token_usage_record line of a rollout: usage is the call (one response of the model), turn_token_usage the sum of the turn so
// far and thread_token_usage the sum of the thread so far. At the last call of a turn the sum of the thread is the usage turn.completed reports on
// stdout: Codex 0.169 reports the thread there, which is the turn for a start and the whole thread for `exec resume` (measured on a local server).
type rolloutRecord struct {
	Type    string `json:"type"`
	Payload struct {
		ThreadID         string     `json:"thread_id"`
		Usage            *callUsage `json:"usage"`
		TurnTokenUsage   *callUsage `json:"turn_token_usage"`
		ThreadTokenUsage *callUsage `json:"thread_token_usage"`
	} `json:"payload"`
}

// reports reports whether s is the usage turn.completed reported.
func (s *callUsage) reports(reported *orch.Usage) bool {
	return s != nil && s.InputTokens == reported.InputTokens && s.CachedInputTokens == reported.CachedTokens && s.OutputTokens == reported.OutputTokens
}

// within reports whether every figure of s is between zero and that of outer (a call within its turn, a turn within its thread).
func (s *callUsage) within(outer *callUsage) bool {
	return s != nil && outer != nil && s.InputTokens >= 0 && s.CachedInputTokens >= 0 && s.OutputTokens >= 0 &&
		s.InputTokens <= outer.InputTokens && s.CachedInputTokens <= outer.CachedInputTokens && s.OutputTokens <= outer.OutputTokens
}

// cliHome is the folder whose sessions subfolder holds the rollouts the CLI of a turn writes, as this process sees it: the journal a login-bound
// turn mounts into its CLI folder, else CODEX_HOME of the process, else <HOME>/.codex, the CLI's default; "" when the environment names none.
func cliHome(turn ports.Turn, env []string) string {
	if turn.LoginBind == "codex" && turn.Journal != "" {
		return turn.Journal
	}
	codexHome, home := "", ""
	for _, kv := range env {
		if v, ok := strings.CutPrefix(kv, "CODEX_HOME="); ok {
			codexHome = v
		} else if v, ok := strings.CutPrefix(kv, "HOME="); ok {
			home = v
		}
	}
	switch {
	case filepath.IsAbs(codexHome):
		return codexHome
	case codexHome == "" && filepath.IsAbs(home):
		return filepath.Join(home, ".codex")
	}
	return ""
}

// rolloutWalk walks the sessions folder of a CLI home. beforeOpen, when set, is called between the Lstat of an entry and its opening: tests replace
// the entry there. The zero value is the walk of production.
type rolloutWalk struct {
	beforeOpen func(parent *os.Root, name string)
}

// rolloutMark is what the rollout of the thread of a turn held before the CLI ran (review of 17 November): for a resume the rollout file and its
// size, read the same way as after the turn; a start has no rollout yet. A record of the turn is one written after the mark.
type rolloutMark struct {
	resumed bool
	// known is false for a resume whose rollout could not be read before the turn: no record can then be shown to be the turn's.
	known bool
	file  os.FileInfo
	size  int64
}

// markRollout reads the mark of the turn before its CLI runs: for a resume the newest rollout of its thread under home and its size.
func markRollout(turn ports.Turn, home string) rolloutMark {
	if turn.Mode != ports.TurnResume {
		return rolloutMark{known: true}
	}
	m := rolloutMark{resumed: true}
	rolloutWalk{}.each(home, turn.NativeHandle, func(_ *os.File, info os.FileInfo) bool {
		m.known, m.file, m.size = true, info, info.Size()
		return true
	})
	return m
}

// turnUsage sets the usage u of a turn that turn.completed reported from the rollout of the thread under home (IMPL-072 A2, live check of 17
// November). `codex exec --json` 0.169 reports on stdout the sum of the thread so far: for a start that is the turn, for `exec resume` every turn
// of the thread, so a resumed turn would be charged again for the turns before it; and no figure of one call to the model. Codex writes after each
// response a token_usage_record with that call (usage) and the sums of the turn and of the thread so far. With the record of the last call of this
// turn (lastCall), u becomes the sum of this turn alone and ContextTokens and ContextOutputTokens the input (cached part included, as the Responses
// API counts it) and the output of its last call. Without it (no rollout, one unreadable for a CLI run as another user, a link, no new record, no
// match) u keeps no context, and the usage of a resumed turn is marked [orch.UsageCumulativeSession], which the Orchestrator never settles, instead
// of being charged as a turn; that of a start stays the turn's.
func turnUsage(u *orch.Usage, mark rolloutMark, home, threadID string) {
	call, sum, ok := lastCall(home, threadID, mark, u)
	if !ok {
		if mark.resumed {
			u.Scope = orch.UsageCumulativeSession
		}
		return
	}
	u.InputTokens, u.CachedTokens, u.OutputTokens = sum.InputTokens, sum.CachedInputTokens, sum.OutputTokens
	u.ContextTokens, u.ContextOutputTokens = call.InputTokens, call.OutputTokens
}

// lastCall returns the usage of the last call of the turn and the sum of the turn from the last token_usage_record of the rollout of the thread. The
// stream names no turn id, so the record is bound to this turn (reviews of 17 November): it is the last record of the newest rollout of this thread
// (its thread_id), it begins after the mark taken before the turn in the same file, which has not shrunk, so it was written by this run; the sum of
// the thread in it is what turn.completed reported, and for a start the sum of the turn is too; a record a later turn appended after it is the last
// one and is refused, and no earlier one is looked for. The figures must nest: the call within the turn, the turn within the thread.
func lastCall(home, threadID string, mark rolloutMark, reported *orch.Usage) (call, sum *callUsage, ok bool) {
	return rolloutWalk{}.lastCall(home, threadID, mark, reported)
}

// lastCall is [lastCall] with the walk w.
func (w rolloutWalk) lastCall(home, threadID string, mark rolloutMark, reported *orch.Usage) (call, sum *callUsage, ok bool) {
	if home == "" || reported == nil || !mark.known || !threadIDPattern.MatchString(threadID) {
		return nil, nil, false
	}
	var last *rolloutRecord
	w.each(home, threadID, func(f *os.File, info os.FileInfo) bool {
		if mark.file != nil && (!os.SameFile(mark.file, info) || info.Size() < mark.size) {
			return true // another file than the one the turn resumed, or one cut short: none is the turn's
		}
		rec, at := readRecord(f, info.Size())
		if rec != nil && at >= mark.size {
			last = rec
		}
		return rec != nil
	})
	if last == nil || last.Payload.ThreadID != threadID {
		return nil, nil, false
	}
	call, sum, thread := last.Payload.Usage, last.Payload.TurnTokenUsage, last.Payload.ThreadTokenUsage
	if !thread.reports(reported) || !mark.resumed && !sum.reports(reported) || !call.within(sum) || !sum.within(thread) || call.InputTokens <= 0 {
		return nil, nil, false
	}
	return call, sum, true
}

// rolloutFile is one rollout of the thread found under the sessions folder: the folder of its day, its name and what Lstat said of it.
type rolloutFile struct {
	day  *os.Root
	name string
	info os.FileInfo
}

// each calls fn with every rollout of the thread in <home>/sessions/YYYY/MM/DD, newest first, open, until fn returns true (reviews of 17
// November). The walk holds the home as an [os.Root] and refuses a link at every level: each folder and file is checked with Lstat through its parent
// root, opened, and the open one must be the same file as the one checked (os.SameFile), so an entry swapped between the two is refused. A file is
// opened with O_NOFOLLOW|O_NONBLOCK, so a FIFO cannot hold it, and given to fn only when the open descriptor is a regular file.
func (w rolloutWalk) each(home, threadID string, fn func(f *os.File, info os.FileInfo) bool) {
	if home == "" || !threadIDPattern.MatchString(threadID) {
		return
	}
	base, err := os.OpenRoot(home)
	if err != nil {
		return
	}
	defer func() { _ = base.Close() }()
	var opened []*os.Root
	defer func() {
		for _, r := range opened {
			_ = r.Close()
		}
	}()
	child := func(parent *os.Root, name string) *os.Root {
		if parent == nil {
			return nil
		}
		info, err := parent.Lstat(name)
		if err != nil || !info.IsDir() {
			return nil
		}
		if w.beforeOpen != nil {
			w.beforeOpen(parent, name)
		}
		r, err := parent.OpenRoot(name)
		if err != nil {
			return nil
		}
		opened = append(opened, r)
		if now, err := r.Stat("."); err != nil || !os.SameFile(info, now) {
			return nil
		}
		return r
	}
	sessions := child(base, "sessions")
	suffix := "-" + threadID + ".jsonl"
	var files []rolloutFile
	for _, y := range numbered(sessions, 4) {
		year := child(sessions, y)
		for _, m := range numbered(year, 2) {
			month := child(year, m)
			for _, d := range numbered(month, 2) {
				day := child(month, d)
				for _, name := range entries(day) {
					if !strings.HasPrefix(name, "rollout-") || !strings.HasSuffix(name, suffix) {
						continue
					}
					if info, err := day.Lstat(name); err == nil && info.Mode().IsRegular() {
						files = append(files, rolloutFile{day: day, name: name, info: info})
					}
				}
			}
		}
	}
	slices.SortFunc(files, func(a, b rolloutFile) int { return b.info.ModTime().Compare(a.info.ModTime()) })
	for _, rf := range files {
		if w.open(rf, fn) {
			return
		}
	}
}

// open opens one rollout found by each and gives it to fn when it is still the regular file Lstat saw; it returns what fn returned.
func (w rolloutWalk) open(rf rolloutFile, fn func(f *os.File, info os.FileInfo) bool) bool {
	if w.beforeOpen != nil {
		w.beforeOpen(rf.day, rf.name)
	}
	f, err := rf.day.OpenFile(rf.name, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return false
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || !os.SameFile(rf.info, info) {
		return false
	}
	return fn(f, info)
}

// numbered returns the names in r of the given number of digits (a year, a month, a day); none when r is nil or unreadable.
func numbered(r *os.Root, digits int) []string {
	var out []string
	for _, name := range entries(r) {
		if len(name) == digits && strings.Trim(name, "0123456789") == "" {
			out = append(out, name)
		}
	}
	return out
}

// entries returns the names in the folder r; none when r is nil or unreadable.
func entries(r *os.Root) []string {
	if r == nil {
		return nil
	}
	dir, err := r.Open(".")
	if err != nil {
		return nil
	}
	defer func() { _ = dir.Close() }()
	names, _ := dir.Readdirnames(-1)
	return names
}

// readRecord returns the last token_usage_record in the end of the open rollout f of the given size and the offset in the file its line begins at,
// or nil when it has none there.
func readRecord(f *os.File, size int64) (last *rolloutRecord, at int64) {
	start := max(0, size-rolloutTail)
	raw, err := io.ReadAll(io.NewSectionReader(f, start, size-start))
	if err != nil {
		return nil, 0
	}
	offset := start
	if start > 0 {
		// The first line of a tail is cut.
		i := bytes.IndexByte(raw, '\n')
		if i < 0 {
			return nil, 0
		}
		raw, offset = raw[i+1:], start+int64(i)+1
	}
	for len(raw) > 0 {
		line, rest, _ := bytes.Cut(raw, []byte("\n"))
		if bytes.Contains(line, []byte(`"token_usage_record"`)) {
			var rec rolloutRecord
			if json.Unmarshal(line, &rec) == nil && rec.Type == "token_usage_record" {
				last, at = &rec, offset
			}
		}
		offset += int64(len(line)) + 1
		raw = rest
	}
	return last, at
}
