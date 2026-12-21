package worksession

import (
	"bytes"
	"encoding/json"
	"os"
	"strings"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/clisupport"
)

func runtimeScalar(s string) string {
	if len(s) > 256 || strings.ContainsAny(s, "\r\n\x00") {
		return ""
	}
	return s
}

// forgetRuntime removes evidence across a skipped/replaced journal segment.
func (t *Tracker) forgetRuntime() {
	for i := range t.turns {
		t.turns[i].Runtime = nil
	}
	switch p := t.parser.(type) {
	case *codexParser:
		p.settings = nil
	case *claudeParser:
		p.runtimeInvalid = true
	}
}

// seedCodexSettings reads at most journalTail before the caller's initial offset.
// A setting after that boundary can never be assigned to an earlier turn. Missing
// bounded-prefix evidence stays unknown; no launch/current config is consulted.
func seedCodexSettings(t *Tracker, c *codexParser, offset int64) {
	if offset <= 0 {
		return
	}
	meta, ok := codexMeta(t.Path)
	if !ok {
		return
	}
	// The version and the session of the rollout come from its header whatever evidence of the runtime the version has: a refusal of the
	// login in a later turn is read by the version too (Sol code review, Codex blocker).
	t.version, c.nativeID = meta.CLIVersion, meta.ID
	if !clisupport.RuntimeEvidence(FormatCodex, meta.CLIVersion) {
		return
	}
	f, err := os.Open(t.Path)
	if err != nil {
		return
	}
	defer f.Close() //nolint:errcheck // read-only journal
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() < offset {
		return
	}
	start := max(offset-journalTail, 0)
	b := make([]byte, offset-start)
	n, _ := f.ReadAt(b, start)
	b = b[:n]
	if start > 0 {
		first := bytes.IndexByte(b, '\n')
		if first < 0 {
			return
		}
		b = b[first+1:]
	}
	end := bytes.LastIndexByte(b, '\n')
	if end < 0 {
		return
	}
	for line := range bytes.SplitSeq(b[:end], []byte{'\n'}) {
		var header struct {
			Type    string `json:"type"`
			Payload struct {
				Type string `json:"type"`
			} `json:"payload"`
		}
		if json.Unmarshal(line, &header) != nil {
			c.settings = nil
			continue
		}
		if header.Type == "event_msg" && header.Payload.Type == "thread_settings_applied" {
			c.apply(t, line)
		}
	}
}
