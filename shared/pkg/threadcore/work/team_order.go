package work

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"unicode/utf8"
)

// TeamOrderPrefix identifies a request published by the representative on the cooperator's evidence.
const TeamOrderPrefix = OwnerDecisionProgressIDPrefix + "team-"

type teamOrder struct {
	Kind     string   `json:"kind"`
	Name     string   `json:"name"`
	Purpose  string   `json:"purpose"`
	Facts    []string `json:"facts"`
	Evidence []string `json:"evidence"`
}

// offerTeamOrder runs only after PublishStatus has checked the cooperator, attempt and basis.
func (s State) offerTeamOrder(cmd PublishStatusInput) (State, []Event, []Outgoing, error) {
	var in struct {
		Offer teamOrder `json:"offer_order"`
	}
	dec := json.NewDecoder(strings.NewReader(cmd.Text))
	dec.DisallowUnknownFields()
	if dec.Decode(&in) != nil || dec.Decode(new(any)) != io.EOF {
		return s, nil, nil, ErrInvalid
	}
	root, text, err := s.teamOrderText(in.Offer)
	if err != nil {
		return s, nil, nil, err
	}
	sum := sha256.Sum256([]byte(cmd.ExecutionRequestID + "\n" + text))
	id := fmt.Sprintf("%s%x", TeamOrderPrefix, sum[:16])
	if s.peerIndex(id) >= 0 {
		return s, nil, nil, nil
	}
	if s.Work.RepresentativeID == "" || s.Work.OwnerID == "" {
		return s, nil, nil, ErrForbidden
	}
	next := s.clone()
	e := notePartControl(&next, root, next.Work.RepresentativeID, id, text, cmd.CommandRef, cmd.Origin)
	return next, []Event{e}, nil, nil
}

func (s State) teamOrderText(o teamOrder) (rootID, body string, orderErr error) {
	clean := func(v string) string { return strings.Join(strings.Fields(v), " ") }
	name, purpose := clean(o.Name), clean(o.Purpose)
	if o.Kind != "team" || name == "" || purpose == "" || utf8.RuneCountInString(name) > 100 || len(o.Facts) > 5 || len(o.Evidence) < 1 || len(o.Evidence) > 5 {
		return "", "", ErrInvalid
	}
	lines := []string{"Команде нужен " + name, "Почему: " + purpose}
	for _, f := range o.Facts {
		if clean(f) == "" {
			return "", "", ErrInvalid
		}
		lines = append(lines, clean(f))
	}
	var root string
	seen := map[string]bool{}
	for _, id := range o.Evidence {
		item, ok := s.Item(id)
		if !ok || seen[id] || item.WorkID != s.Work.ID || item.kind() != ItemKindTask || clean(item.Goal) == "" {
			return "", "", ErrInvalid
		}
		seen[id] = true
		title := []rune(clean(item.Goal))
		lines = append(lines, "Задача «"+string(title[:min(120, len(title))])+"»")
		for depth := 0; item.ParentID != ""; depth++ {
			if depth >= len(s.Items) {
				return "", "", ErrInvalid
			}
			item, ok = s.Item(item.ParentID)
			if !ok || item.WorkID != s.Work.ID {
				return "", "", ErrInvalid
			}
		}
		if item.kind() != ItemKindTask || item.SourceMessageID == "" || root != "" && root != item.ID {
			return "", "", ErrInvalid
		}
		root = item.ID
	}
	text := strings.Join(lines, "\n")
	if len(text) > 4<<10 {
		return "", "", ErrInvalid
	}
	return root, text, nil
}
