package worksession

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

// fakeJournal writes the session journal of the CLI a fake agent stands in
// for, in the shape the pinned CLIs write (journal_codex.go,
// journal_claude.go), so a fake host exercises the same host code: a native
// session id, one turn per line read, its end and its answer.
type fakeJournal struct {
	format string
	file   *os.File
	id     string
	turn   int
}

// errFakeResume is a resume of a native session without a journal: the
// fake agent exits like a CLI that cannot find it.
var errFakeResume = errors.New("fake agent: no session to resume")

// openFakeJournal opens the journal of native id under root (the CLI's
// journal directory) for a session in cwd. A resume needs an existing
// journal; a new session gets a new id when none is given.
func openFakeJournal(format, root, cwd, id string, resume bool) (*fakeJournal, error) {
	if format != FormatCodex && format != FormatClaude {
		return nil, ErrInvalid
	}
	if id == "" {
		if resume {
			return nil, errFakeResume
		}
		id = fakeUUID()
	}
	path, err := FindJournal(format, root, id)
	switch {
	case err == nil:
	case resume:
		return nil, errFakeResume
	default:
		now := time.Now().UTC()
		if format == FormatCodex {
			path = filepath.Join(root, now.Format("2006/01/02"), "rollout-"+now.Format("2006-01-02T15-04-05")+"-"+id+".jsonl")
		} else {
			path = filepath.Join(root, claudeSlug(cwd), id+".jsonl")
		}
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			return nil, err
		}
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600) //nolint:gosec // the fake agent's own journal under its session's journal tree
	if err != nil {
		return nil, err
	}
	j := &fakeJournal{format: format, file: f, id: id}
	if info, err := f.Stat(); err == nil && info.Size() == 0 && format == FormatCodex {
		j.write(map[string]any{"type": "session_meta", "payload": map[string]any{
			"id": id, "session_id": id, "cwd": cwd, "originator": "breans-fake", "cli_version": FakeVersion,
			"timestamp": time.Now().UTC().Format(time.RFC3339Nano),
		}})
	}
	return j, nil
}

// claudeSlug is the project directory Claude Code names after a folder:
// every character but a letter or digit becomes "-".
func claudeSlug(dir string) string {
	b := []byte(dir)
	for i, c := range b {
		if (c < 'a' || c > 'z') && (c < 'A' || c > 'Z') && (c < '0' || c > '9') {
			b[i] = '-'
		}
	}
	return string(b)
}

func fakeUUID() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

func (j *fakeJournal) write(v any) {
	raw, err := json.Marshal(v)
	if err == nil {
		_, _ = j.file.Write(append(raw, '\n'))
	}
}

// start records the person's message as a new turn.
func (j *fakeJournal) start(text string) {
	if j == nil {
		return
	}
	j.turn++
	id := fmt.Sprintf("%s-turn-%d", j.id[:8], j.turn)
	if j.format == FormatCodex {
		j.write(map[string]any{"type": "event_msg", "payload": map[string]any{"type": "task_started", "turn_id": id}})
		j.write(map[string]any{"type": "event_msg", "payload": map[string]any{
			"type": "item_completed", "turn_id": id,
			"item": map[string]any{"type": "UserMessage", "content": []any{map[string]any{"type": "text", "text": text}}},
		}})
		return
	}
	j.write(map[string]any{"type": "user", "uuid": id, "message": map[string]any{"role": "user", "content": text}})
}

// finish records the end of the turn with its answer, or its interruption.
func (j *fakeJournal) finish(answer string, interrupted bool) {
	if j == nil {
		return
	}
	id := fmt.Sprintf("%s-turn-%d", j.id[:8], j.turn)
	if j.format == FormatCodex {
		if interrupted {
			j.write(map[string]any{"type": "event_msg", "payload": map[string]any{"type": "turn_aborted", "turn_id": id, "reason": "interrupted"}})
			return
		}
		j.write(map[string]any{"type": "event_msg", "payload": map[string]any{"type": "token_count", "info": map[string]any{"last_token_usage": map[string]any{"input_tokens": 0, "output_tokens": 0}}}})
		j.write(map[string]any{"type": "event_msg", "payload": map[string]any{"type": "task_complete", "turn_id": id, "last_agent_message": answer}})
		return
	}
	if interrupted {
		j.write(map[string]any{"type": "user", "message": map[string]any{"role": "user", "content": []any{map[string]any{"type": "text", "text": "[Request interrupted by user]"}}}})
		return
	}
	j.write(map[string]any{"type": "assistant", "message": map[string]any{"id": id, "role": "assistant", "content": []any{map[string]any{"type": "text", "text": answer}}, "stop_reason": "end_turn"}})
	j.write(map[string]any{"type": "system", "subtype": "turn_duration"})
}

func (j *fakeJournal) close() {
	if j != nil {
		_ = j.file.Close()
	}
}
