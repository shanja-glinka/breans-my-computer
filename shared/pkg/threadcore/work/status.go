package work

import (
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore"
)

// MaxStatusBytes bounds the text of a status of the work; it equals workbridgev1.MaxStatusBytes.
const MaxStatusBytes = 8 << 10

// WorkStatus is the description of the state of the work the cooperator published (K92, W11). Text is the description,
// BasisSeq the sequence of the last event of the work it is based on, so the overview shows how far the work moved on
// since (INV-14), AuthorID who published it (always the cooperator) and AtMs when. Version starts at 1 and grows by one with
// every publication; a published version never changes. A work without a cooperator has no status, and nothing writes one
// for it: no status means "no description" (INV-11).
type WorkStatus struct { //nolint:revive // The design names it WorkStatus (K92).
	Text     string
	BasisSeq int64
	AuthorID string
	AtMs     int64
	Version  int64
}

// PublishStatusInput is the command by which the cooperator publishes the status of the work: the participant of the
// attempt ExecutionRequestID is the author, and only the cooperator is one. NowMs is the time of the command and is
// required.
type PublishStatusInput struct {
	CommandRef         string
	Origin             threadcore.Origin
	ExecutionRequestID string
	Text               string
	BasisSeq           int64
	NowMs              int64
}

// PublishStatus publishes a new version of the status of the work from the current attempt of the cooperator (K92). The
// text is non-empty, text, and at most MaxStatusBytes; BasisSeq is the sequence of the last event the description rests on,
// from 1 up to the last event of the work now; the version grows by one and the previous version is not changed. The
// attempt does not end. The same text on the same basis as the status that stands changes nothing. Anyone but the
// cooperator is refused (ErrForbidden; the ambient with CodeAmbientOnlyObserves), and so is a work whose Core did not
// announce the protocol (CodeCoopUnavailable): its journal would hold an event that Core cannot read. A refused command
// changes nothing.
func (s State) PublishStatus(cmd PublishStatusInput) (State, []Event, []Outgoing, error) {
	if err := s.begin(cmd.CommandRef, cmd.Origin); err != nil {
		return s, nil, nil, err
	}
	if !s.Work.Coop {
		return s, nil, nil, coded(ErrForbidden, CodeCoopUnavailable, "work %q did not announce the cooperation protocol, so it records no status", s.Work.ID)
	}
	if cmd.ExecutionRequestID == "" {
		return s, nil, nil, fmt.Errorf("%w: a status needs an attempt", ErrInvalid)
	}
	ai := s.attemptIndex(cmd.ExecutionRequestID)
	if ai < 0 {
		return s, nil, nil, fmt.Errorf("%w: attempt %q", ErrNotFound, cmd.ExecutionRequestID)
	}
	if err := s.refuseAmbientAction(cmd.ExecutionRequestID, "status"); err != nil {
		return s, nil, nil, err
	}
	actor := s.Attempts[ai].ParticipantID
	if coop := s.cooperator(); coop == "" || actor != coop {
		return s, nil, nil, fmt.Errorf("%w: %q publishes no status, only the cooperator does", ErrForbidden, actor)
	}
	if s.disposition(ai) != threadcore.DispositionJudge {
		return s, nil, nil, fmt.Errorf("%w: attempt %q is not current", ErrInvalidTransition, cmd.ExecutionRequestID)
	}
	if cmd.NowMs <= 0 {
		return s, nil, nil, fmt.Errorf("%w: a status needs the time of the command", ErrInvalid)
	}
	if strings.TrimSpace(cmd.Text) == "" {
		return s, nil, nil, fmt.Errorf("%w: a status has no text", ErrInvalid)
	}
	if len(cmd.Text) > MaxStatusBytes {
		return s, nil, nil, fmt.Errorf("%w: a status is longer than %d bytes", ErrInvalid, MaxStatusBytes)
	}
	if !utf8.ValidString(cmd.Text) || strings.ContainsRune(cmd.Text, 0) {
		// Core refuses a payload with a NUL or invalid UTF-8 as a whole, which would hold back the projection of the work.
		return s, nil, nil, fmt.Errorf("%w: a status is not text", ErrInvalid)
	}
	if last := s.NextSeq - 1; cmd.BasisSeq < 1 || cmd.BasisSeq > last {
		return s, nil, nil, fmt.Errorf("%w: a status rests on event %d, the work has events 1 to %d", ErrInvalid, cmd.BasisSeq, last)
	}
	if strings.HasPrefix(strings.TrimSpace(cmd.Text), "{") && strings.Contains(cmd.Text, `"offer_order"`) {
		return s.offerTeamOrder(cmd)
	}
	if s.Status != nil && s.Status.Text == cmd.Text && s.Status.BasisSeq == cmd.BasisSeq {
		return s, nil, nil, nil
	}
	next := s.clone()
	version := int64(1)
	if s.Status != nil {
		version = s.Status.Version + 1
	}
	next.Status = &WorkStatus{Text: cmd.Text, BasisSeq: cmd.BasisSeq, AuthorID: actor, AtMs: cmd.NowMs, Version: version}
	return next, []Event{newEvent(&next, EventStatusPublished, "", cmd.CommandRef, cmd.Origin)}, nil, nil
}

// statusEntry renders the last status of the work for the cooperator: which version stands, what it rests on and how far
// the work moved since. The text is not repeated, because the cooperator wrote it.
func (s State) statusEntry() string {
	last := s.NextSeq - 1
	if s.Status == nil {
		return fmt.Sprintf("The work is at event %d. No status of the work is published yet.", last)
	}
	return fmt.Sprintf("The work is at event %d. The status that stands is version %d, based on event %d (%d events behind). Publish a new one with status, giving the event it rests on as basisSeq.",
		last, s.Status.Version, s.Status.BasisSeq, max(last-s.Status.BasisSeq, 0))
}
