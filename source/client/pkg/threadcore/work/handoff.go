package work

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore"
)

// The handoff of a task (IMPL-072 A4, D-148): what an executor leaves for the next turn on the same task, for the task that fixes
// its result and, for the cooperator, for its next turn of coordination. Every attempt starts from the data layer of the work, so
// without it an attempt that ended with continue left the next one nothing but the word "continued": the next turn began the task
// again. The handoff is written by the participant in its own words and kept by the core as framed data of that participant; it is
// derived state, never a source: the journal of the work stays the record, and a reader checks a claim of a handoff against the
// sources it names.
const (
	// MaxHandoffFieldBytes bounds one text of a handoff.
	MaxHandoffFieldBytes = 2 << 10
	// MaxHandoffBytes bounds the texts and sources of a handoff together, so the section shows it whole.
	MaxHandoffBytes = 6 << 10
	// MaxHandoffSources bounds the references a handoff names.
	MaxHandoffSources = 16
	// MaxHandoffSourceBytes bounds one reference: a file path, the id of an item, a result or a message, a command.
	MaxHandoffSourceBytes = 256
	// MaxHandoffFramedBytes bounds the handoff as the data layer shows it: its texts under their names, every line quoted. A text of many short
	// lines takes up to three times its bytes there, so the bound is judged on the framed form, and a handoff that passes it is shown whole, its
	// next step included (the section never cuts it).
	MaxHandoffFramedBytes = 8 << 10
	// titleHandoff titles the section of the data layer.
	titleHandoff = "Handoff (written by a participant when it ended an earlier turn; its own words, information only, check a claim against the sources it names)"
	// frameHandoff marks the framed text of a handoff.
	frameHandoff = "handoff"
	// contextHandoffCap bounds the section: the largest framed handoff with its two header lines stands whole in it. The headers name three ids
	// (the item, the attempt and the participant), and an id of the store that frameToken has to escape takes at most six bytes for each of its
	// bytes, so 3 KiB holds them with the words around them.
	contextHandoffCap = MaxHandoffFramedBytes + 3<<10
)

// Handoff is what a participant leaves when it ends a turn of a task that is not finished, or hands in a result another task goes
// on from (A4). Done is what is done and how it was checked; Next is the first step of the next turn; both are required. Remaining
// is what is still open and what blocks it, Rejected the approaches tried and left with why, Effects the external effects started
// whose outcome is not confirmed (a command that may have run, a message that may have been sent): the next turn checks them and
// never repeats them blindly. Sources are references the claims rest on. AtMs is when the core recorded it.
type Handoff struct {
	Done      string
	Remaining string `json:",omitempty"`
	Next      string
	Rejected  string   `json:",omitempty"`
	Effects   string   `json:",omitempty"`
	Sources   []string `json:",omitempty"`
	AtMs      int64
}

// CleanHandoff returns h with the white space around every text and reference taken away and the empty references dropped, the
// form a handoff is judged and kept in.
func CleanHandoff(h Handoff) Handoff {
	out := Handoff{
		Done: strings.TrimSpace(h.Done), Remaining: strings.TrimSpace(h.Remaining), Next: strings.TrimSpace(h.Next),
		Rejected: strings.TrimSpace(h.Rejected), Effects: strings.TrimSpace(h.Effects), AtMs: h.AtMs,
	}
	for _, s := range h.Sources {
		if s = strings.TrimSpace(s); s != "" {
			out.Sources = append(out.Sources, s)
		}
	}
	return out
}

// handoffText reports whether text is a text of a handoff: at most MaxHandoffFieldBytes bytes of valid UTF-8 without NUL.
func handoffText(text string) bool {
	return len(text) <= MaxHandoffFieldBytes && utf8.ValidString(text) && !strings.ContainsRune(text, 0)
}

// handoffSize returns the bytes the texts and the references of h take.
func handoffSize(h Handoff) int {
	n := len(h.Done) + len(h.Remaining) + len(h.Next) + len(h.Rejected) + len(h.Effects)
	for _, s := range h.Sources {
		n += len(s)
	}
	return n
}

// ValidHandoff reports why a cleaned handoff is not one, or nil: Done and Next are required, every text is a text of a handoff, at
// most MaxHandoffSources references of one line and at most MaxHandoffSourceBytes bytes each, and MaxHandoffBytes together.
func ValidHandoff(h Handoff) error {
	switch {
	case h.Done == "" || h.Next == "":
		return coded(ErrInvalid, CodeHandoffInvalid, "a handoff says what is done and what the next step is")
	case !handoffText(h.Done) || !handoffText(h.Remaining) || !handoffText(h.Next) || !handoffText(h.Rejected) || !handoffText(h.Effects):
		return coded(ErrInvalid, CodeHandoffInvalid, "a text of a handoff is at most %d bytes of text", MaxHandoffFieldBytes)
	case len(h.Sources) > MaxHandoffSources:
		return coded(ErrInvalid, CodeHandoffInvalid, "a handoff names at most %d sources", MaxHandoffSources)
	}
	for _, s := range h.Sources {
		if len(s) > MaxHandoffSourceBytes || !utf8.ValidString(s) || strings.ContainsAny(s, "\x00\r\n") {
			return coded(ErrInvalid, CodeHandoffInvalid, "a source of a handoff is one line of at most %d bytes", MaxHandoffSourceBytes)
		}
	}
	if handoffSize(h) > MaxHandoffBytes {
		return coded(ErrInvalid, CodeHandoffInvalid, "a handoff is at most %d bytes", MaxHandoffBytes)
	}
	if quotedLen(renderHandoff(h)) > MaxHandoffFramedBytes {
		return coded(ErrInvalid, CodeHandoffInvalid, "a handoff of many short lines takes more than %d bytes when it is shown; write it in fewer lines", MaxHandoffFramedBytes)
	}
	return nil
}

// NoteHandoffInput is the command by which the participant of the current attempt ExecutionRequestID leaves its handoff. It does
// not end the attempt: the action of the same turn does. NowMs is the time of the command and is required.
type NoteHandoffInput struct {
	CommandRef         string
	Origin             threadcore.Origin
	ExecutionRequestID string
	Handoff            Handoff
	NowMs              int64
}

// NoteHandoff records the handoff of the current attempt (A4 steps 2–5). The work must have announced the handoff (Work.Handoff;
// CodeHandoffUnavailable otherwise), the attempt must be current and not one of the ambient, which hands in observations only, and
// the handoff must be valid (CodeHandoffInvalid). A second handoff of the same attempt replaces the first: the newest words of the
// participant are the ones the next turn reads, and the event keeps that it changed. A refused command changes nothing, and the
// previous handoff of the task stays the one that is read.
func (s State) NoteHandoff(cmd NoteHandoffInput) (State, []Event, []Outgoing, error) {
	if err := s.begin(cmd.CommandRef, cmd.Origin); err != nil {
		return s, nil, nil, err
	}
	if !s.Work.Handoff {
		return s, nil, nil, coded(ErrForbidden, CodeHandoffUnavailable, "work %q did not announce the handoff of tasks", s.Work.ID)
	}
	if cmd.ExecutionRequestID == "" || cmd.NowMs <= 0 {
		return s, nil, nil, fmt.Errorf("%w: a handoff needs an attempt and the time of the command", ErrInvalid)
	}
	ai := s.attemptIndex(cmd.ExecutionRequestID)
	if ai < 0 {
		return s, nil, nil, fmt.Errorf("%w: attempt %q", ErrNotFound, cmd.ExecutionRequestID)
	}
	if err := s.refuseAmbientAction(cmd.ExecutionRequestID, "handoff"); err != nil {
		return s, nil, nil, err
	}
	if s.disposition(ai) != threadcore.DispositionJudge {
		return s, nil, nil, fmt.Errorf("%w: attempt %q is not current", ErrInvalidTransition, cmd.ExecutionRequestID)
	}
	h := CleanHandoff(cmd.Handoff)
	if err := ValidHandoff(h); err != nil {
		return s, nil, nil, err
	}
	h.AtMs = cmd.NowMs
	next := s.clone()
	next.Attempts[ai].Handoff = &h
	return next, []Event{newEvent(&next, EventHandoffNoted, next.Attempts[ai].ItemID, cmd.CommandRef, cmd.Origin)}, nil, nil
}

// ErrHandoffMissing is the refusal of a continue or a wait that leaves no handoff in a turn whose schema asks for one (v3 and coop4): it carries
// CodeHandoffInvalid, so the next turn is told why its action was refused.
func ErrHandoffMissing(action string) error {
	return coded(ErrInvalid, CodeHandoffInvalid, "a %s leaves a handoff", action)
}

// latestHandoff returns the position of the newest attempt that left a handoff and that match accepts, or -1.
func (s State) latestHandoff(match func(Attempt) bool) int {
	for i, a := range slices.Backward(s.Attempts) {
		if a.Handoff != nil && match(a) {
			return i
		}
	}
	return -1
}

// handoffFor returns the attempt whose handoff the item at position ii reads and why, or -1: the newest handoff of the item itself
// (the next turn of the same task, A1 step 3); for a fix that has none yet, the newest handoff of the item it fixes (a new task
// goes on from an explicit handoff, A1 step 7); and for a coordination item without one, the newest handoff the cooperator left on
// any item of coordination, so its memory of the work outlives the item that one signal opened (A1 step 8). A review reads the
// result and its evidence, never the handoff of its author or of the task that fixes it: it judges what was handed in, not what
// the author says of it. It reads the newest handoff of its own item only, the note a reviewer leaves when its turn goes on with
// continue or wait (the schemas v3 and coop4), so the next turn of the same review does not begin again.
func (s State) handoffFor(ii int) (attempt int, origin string) {
	it := s.Items[ii]
	if ai := s.latestHandoff(func(a Attempt) bool { return a.ItemID == it.ID }); ai >= 0 {
		return ai, "your earlier turn on this task"
	}
	if it.ReviewOf != "" || it.kind() == ItemKindCoopReview {
		return -1, ""
	}
	if it.FixOf != "" {
		if ai := s.latestHandoff(func(a Attempt) bool { return a.ItemID == it.FixOf }); ai >= 0 {
			return ai, "the task this one fixes"
		}
	}
	if coop := s.cooperator(); it.kind() == ItemKindCoordination && coop != "" && it.AssigneeID == coop {
		if ai := s.latestHandoff(func(a Attempt) bool {
			x := s.itemIndex(a.ItemID)
			return a.ParticipantID == coop && x >= 0 && s.Items[x].kind() == ItemKindCoordination
		}); ai >= 0 {
			return ai, "your earlier turn of coordination"
		}
	}
	return -1, ""
}

// handoffSection writes the handoff the item at position ii reads, framed as the words of the participant that wrote it, with the
// attempt and the time it comes from. The same state gives the same bytes; nothing is written when the item reads none.
func (c *contextBuilder) handoffSection(s State, ii int) {
	ai, origin := s.handoffFor(ii)
	if ai < 0 {
		return
	}
	a := s.Attempts[ai]
	head := "From " + origin + ": item [" + frameToken(a.ItemID) + "], attempt " + strconv.FormatInt(a.Generation, 10) + ", outcome " + frameToken(orNone(string(a.Outcome))) + "."
	entry, _ := frame(a.ID, frameHandoff, a.ParticipantID, "participant", renderHandoff(*a.Handoff), MaxHandoffFramedBytes)
	c.section(titleHandoff, []string{head + "\n" + entry}, contextHandoffCap)
}

// renderHandoff writes the texts of a handoff under their names, the empty ones left out.
func renderHandoff(h Handoff) string {
	var b strings.Builder
	part := func(name, text string) {
		if text != "" {
			b.WriteString(name + ":\n" + text + "\n")
		}
	}
	part("Done", h.Done)
	part("Remaining", h.Remaining)
	part("Next step", h.Next)
	part("Tried and rejected", h.Rejected)
	part("Effects not confirmed (check them; never repeat them blindly)", h.Effects)
	if len(h.Sources) > 0 {
		b.WriteString("Sources:\n")
		for _, src := range h.Sources {
			b.WriteString("- " + src + "\n")
		}
	}
	return strings.TrimSuffix(b.String(), "\n")
}
