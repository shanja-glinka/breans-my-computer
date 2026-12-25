package fakecli

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	orch "github.com/shanja-glinka/agent-threads/services/main/internal/domain/orchestration"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
)

// MutualReplyMode is how the fake answers in a mutual round (the
// RUNNER_FAKE_CONTINUE switch of the TypeScript fake).
type MutualReplyMode string

// Mutual reply modes. Any other value behaves as [ReplyAddressed].
const (
	// ReplyAddressed replies only when another agent named this agent in the
	// reaction window and abstains otherwise (INTERACTION.md: an agent
	// answers people by default and another agent only with a new ground).
	ReplyAddressed MutualReplyMode = "addressed"
	// ReplyAlways always replies, which fills every mutual round.
	ReplyAlways MutualReplyMode = "always"
	// ReplyNever always abstains after round 0.
	ReplyNever MutualReplyMode = "never"
)

// Executor answers deterministically for one executor name. It keeps no
// state between turns and is safe for concurrent use.
type Executor struct {
	name     string
	delay    time.Duration
	mode     MutualReplyMode
	measured bool
	// version is what Probe reports; empty is "fake".
	version string
}

var _ ports.CLIExecutor = (*Executor)(nil)

// New builds a fake for executor name (codex or claude) with a default
// delay; mutual rounds follow [ReplyAddressed].
func New(name string, delay time.Duration) *Executor {
	return NewWithMode(name, delay, ReplyAddressed)
}

// NewWithMode is [New] with an explicit [MutualReplyMode] for mutual rounds
// of a discussion; an unknown mode behaves as [ReplyAddressed].
func NewWithMode(name string, delay time.Duration, mode MutualReplyMode) *Executor {
	return &Executor{name: name, delay: delay, mode: mode}
}

// WithMeasuredUsage returns a copy whose complete usage is reported as a
// measured turn delta (Synthetic=false), the shape a real CLI reports. The
// HOST_FAKE host uses it so dev and stage settle a product hold through the
// same receipt -> Orchestrator -> Core path as production: a reply closes
// its reservation with the fake's own token counts priced by the reserved
// model's tariff, instead of holding it until the week ends. The fake still
// calls no model; [fake:partialusage] keeps the incomplete, held case.
func (e *Executor) WithMeasuredUsage() *Executor {
	c := *e
	c.measured = true
	return &c
}

// Probe implements [ports.CLIExecutor].
func (e *Executor) Probe(context.Context) (ports.Capabilities, error) {
	return ports.Capabilities{
		Executor: e.name, CLIVersion: firstNonEmpty(e.version, "fake"), BinaryDigest: "fake:" + e.name,
		// mcp:per-job: a turn of a Work gets its per-job skill server like a real CLI's (the fake never calls it and answers the
		// action schema), so the stand's fake personal host takes Work turns (IMPL-077).
		Features: []string{"start", "resume", "cancel", "model", "effort", "output_schema", "usage", "tools:none", "mcp:per-job"},
	}, nil
}

// Markers are the switches parsed from a prompt; unknown markers are ignored.
type Markers struct {
	Invalid, Fail, NotStarted, Timeout, Abstain, PartialUsage bool
	Delay                                                     *time.Duration
	Stance, Addressee                                         string
	// Format and File shape a v2 Messenger reply (IMPL-050 MF): the
	// reply format and the name of one file made from content.
	Format, File string
	// Remind is the number of minutes a live conversation sets a reminder for; 0 sets none.
	Remind int
}

// markerRe finds one [fake:name] or [fake:name=value] marker.
var markerRe = regexp.MustCompile(`\[fake:([a-z]+)(?:=([^\]]+))?\]`)

// anyMarkerRe finds any [fake:...] fragment, to strip it from answer text.
var anyMarkerRe = regexp.MustCompile(`\[fake:[^\]]*\]`)

// ParseMarkers extracts [Markers] from prompt. A repeated marker keeps its
// last value. Stance is kept as written; the discussion answer ignores a
// value that is not a stance of the output contract.
func ParseMarkers(prompt string) Markers {
	var m Markers
	for _, match := range markerRe.FindAllStringSubmatch(prompt, -1) {
		switch match[1] {
		case "invalid":
			m.Invalid = true
		case "fail":
			m.Fail = true
		case "notstarted":
			m.NotStarted = true
		case "timeout":
			m.Timeout = true
		case "abstain":
			m.Abstain = true
		case "partialusage":
			m.PartialUsage = true
		case "delay":
			if ms, err := strconv.Atoi(match[2]); err == nil && ms >= 0 {
				d := time.Duration(ms) * time.Millisecond
				m.Delay = &d
			}
		case "stance":
			m.Stance = match[2]
		case "addressee":
			m.Addressee = match[2]
		case "format":
			m.Format = match[2]
		case "file":
			m.File = match[2]
		case "remind":
			if n, err := strconv.Atoi(match[2]); err == nil && n > 0 {
				m.Remind = n
			}
		}
	}
	return m
}

// failure is a fake executor error with a safe class.
type failure string

func (f failure) Error() string { return "fake: " + string(f) }

// Safe returns the diagnostic class.
func (f failure) Safe() string { return "fake_" + string(f) }

// Run implements [ports.CLIExecutor]. Markers are read from the system and
// the user prompt; the answer is [Executor.Answer]. It returns
// [ports.ErrNotStarted] for [fake:notstarted], the context error when
// cancelled during the delay and a fake failure for [fake:fail].
func (e *Executor) Run(ctx context.Context, turn ports.Turn, events chan<- ports.TurnEvent) (ports.TurnResult, error) {
	m := ParseMarkers(turn.SystemPrompt + " " + turn.UserPrompt)
	if m.NotStarted {
		return ports.TurnResult{}, fmt.Errorf("%w: marker", ports.ErrNotStarted)
	}
	started := time.Now()
	if events != nil {
		events <- ports.TurnEvent{Type: "turn.started"}
	}
	wait := e.delay
	if m.Delay != nil {
		wait = *m.Delay
	}
	if m.Timeout {
		wait = 24 * time.Hour
	}
	t := time.NewTimer(wait)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ports.TurnResult{}, ctx.Err()
	case <-t.C:
	}
	if m.Fail {
		return ports.TurnResult{}, failure("requested")
	}
	if turn.WorkSkillMCPAddress != "" && len(schemaProperties(turn.OutputSchema)) == 0 {
		// A turn of a Work with the native skills has no output schema: its action is staged through work_prepare, as a real
		// CLI does with the per-job server, or the work core counts the turn as a continue (IMPL-077).
		if err := prepareWorkAction(ctx, turn); err != nil {
			return ports.TurnResult{}, failure("work_prepare: " + err.Error())
		}
	}
	handle := turn.NativeHandle
	if turn.Mode == ports.TurnStart || handle == "" {
		handle = fmt.Sprintf("fake-%s-%d", e.name, started.UnixNano())
	}
	answer, err := json.Marshal(e.Answer(turn.OutputSchema, turn.SystemPrompt, turn.UserPrompt, m, attachmentNotes(turn.Prepared)))
	if err != nil {
		return ports.TurnResult{}, fmt.Errorf("fake answer: %w", err)
	}
	raw := string(answer)
	output := json.RawMessage(answer)
	if m.Invalid {
		raw, output = "not json {", json.RawMessage("null")
	}
	channel := "user-prefix"
	if e.name == "claude" {
		channel = "system"
	}
	return ports.TurnResult{
		Output: output, RawText: raw, NativeHandle: handle, Model: firstNonEmpty(turn.Model, "fake-"+e.name),
		Channel: channel, DurationMS: time.Since(started).Milliseconds(),
		Usage: &orch.Usage{
			Scope: orch.UsageTurnDelta, SeriesID: handle, Model: firstNonEmpty(turn.Model, "fake-"+e.name),
			InputTokens: int64(len(turn.SystemPrompt) + len(turn.UserPrompt)), OutputTokens: int64(len(raw)),
			Complete: !m.PartialUsage, Synthetic: !e.measured,
		},
	}, nil
}

// Answer builds the object a run asks for, chosen by its schema in the
// order of the TypeScript fake: an ambient digest (D-60), a thread title
// (D-43), a prepare-profile answer (IMPL-037 block F), a pool-setup cooperator
// turn (IMPL-067 slice 9C-1) or a scenario run of its check (slice 9C-2), the action of a Work turn (the schemas v1, v2,
// coop1 and ambient1 of IMPL-067), a Messenger text
// reply ({"reply"} or a schema without properties) and otherwise the output
// pair of a discussion turn, derived from both prompts and the markers. It
// never interprets the conversation (INV-08).
func (e *Executor) Answer(schema json.RawMessage, systemPrompt, userPrompt string, m Markers, attachmentNotes string) any {
	props := schemaProperties(schema)
	switch {
	case isDigestSchema(props):
		return buildDigest(userPrompt)
	case isTitleSchema(props):
		return buildTitle(userPrompt)
	case isPersonaPreparationSchema(props):
		return buildPersonaPreparation(userPrompt)
	case isCooperatorSchema(props):
		return buildCooperator(userPrompt)
	case isRoleAuthorSchema(props):
		return buildRoleAuthor(userPrompt)
	case isTabletopSchema(props):
		return buildTabletop(userPrompt)
	case isWorkActionSchema(props):
		return buildWorkAction(schema, props, systemPrompt, userPrompt)
	case isRichReplySchema(props):
		return buildRichReply(e.name, clip(withoutMarkers(userPrompt), 200), m)
	case isReplySchema(props):
		return map[string]string{"reply": fmt.Sprintf("Ответ fake %s: %s", e.name, clip(withoutMarkers(userPrompt), 200))}
	default:
		return buildPair(e.name, m, readPromptContext(systemPrompt, userPrompt), e.mode, attachmentNotes)
	}
}

// schemaProperties returns the property names of a run schema; nil when
// the schema is absent or carries no properties object.
func schemaProperties(schema json.RawMessage) map[string]json.RawMessage {
	var s struct {
		Properties map[string]json.RawMessage `json:"properties"`
	}
	if json.Unmarshal(schema, &s) != nil {
		return nil
	}
	return s.Properties
}

// has reports whether props declares the property name.
func has(props map[string]json.RawMessage, name string) bool {
	_, ok := props[name]
	return ok
}

// isReplySchema recognises a Messenger text reply ({"reply": string});
// Messenger sends no schema at all, which is read the same way.
func isReplySchema(props map[string]json.RawMessage) bool {
	return has(props, "reply") || len(props) == 0
}

// isRichReplySchema recognises the v2 Messenger reply {format, reply, files}.
func isRichReplySchema(props map[string]json.RawMessage) bool {
	return has(props, "format") && has(props, "reply") && has(props, "files")
}

// richReply is the v2 Messenger reply object.
type richReply struct {
	Format string     `json:"format"`
	Reply  string     `json:"reply"`
	Files  []richFile `json:"files"`
}

type richFile struct {
	Name    string `json:"name"`
	Content string `json:"content"`
}

// buildRichReply answers the v2 contract: plain text by default, a fixed
// Markdown or HTML sample with a table and a fenced code block for
// [fake:format=markdown|html], and one file made from content for
// [fake:file=<name>]. It never interprets the conversation (INV-08).
func buildRichReply(executor, echo string, m Markers) richReply {
	head := fmt.Sprintf("Ответ fake %s: %s", executor, echo)
	out := richReply{Format: "plain", Reply: head, Files: []richFile{}}
	files := "0"
	if m.File != "" {
		files = "1"
	}
	switch m.Format {
	case "markdown":
		out.Format = "markdown"
		out.Reply = "## Ответ fake " + executor + "\n\n| Проверка | Итог |\n|:--|--:|\n| формат | markdown |\n| файлы | " + files + " |\n\n- [x] таблица\n- [ ] запуск кода\n\n```sql\nSELECT 1 < 2 AS ok;\n```"
	case "html":
		out.Format = "html"
		out.Reply = "<b>Ответ fake " + executor + "</b>\nПример запроса:\n```sql\nSELECT 1 < 2 AS ok;\n```\n<i>Запрос не выполнялся.</i>"
	}
	if m.File != "" {
		out.Files = append(out.Files, richFile{Name: m.File, Content: "# Отчёт fake " + executor + "\n\n" + echo + "\n"})
	}
	return out
}

// withoutMarkers drops the markers and collapses whitespace.
func withoutMarkers(prompt string) string {
	return strings.Join(strings.Fields(anyMarkerRe.ReplaceAllString(prompt, "")), " ")
}

// clip cuts s to n characters, ending a cut text with an ellipsis.
func clip(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return strings.TrimSpace(string(r[:n-1])) + "…"
}

func firstNonEmpty(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// attachmentNotes joins the delivery status lines of a turn's attachments,
// as the TypeScript fake appended them to the position's assumptions.
func attachmentNotes(prepared []ports.PreparedAttachment) string {
	notes := make([]string, 0, len(prepared))
	for _, p := range prepared {
		notes = append(notes, p.Note)
	}
	return strings.Join(notes, " ")
}
