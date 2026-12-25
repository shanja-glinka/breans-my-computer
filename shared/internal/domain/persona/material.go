package persona

import (
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"
)

// MaterialAssessment separates the extractor's unverified genre assessment
// from counts computed by the application over the actual observation material.
// It does not establish personality, authorship or recognizable imitation.
type MaterialAssessment struct {
	Kind                  string `json:"kind"`
	Basis                 string `json:"basis,omitempty"`
	AuthorLineCount       int    `json:"authorLineCount"`
	UniqueAuthorLineCount int    `json:"uniqueAuthorLineCount"`
	SelectedLineCount     int    `json:"selectedLineCount"`
	SelectedAuthorCount   int    `json:"selectedAuthorCount"`
	TotalLineCount        int    `json:"totalLineCount"`
	Truncated             bool   `json:"truncated"`
}

// SelectObservationMaterial budgets complete lines, prioritizing the chosen
// author's speech before neighboring context. Original indices survive selection;
// evidence and displayed examples must be checked against the returned dialogue.
// An oversized line is omitted, never presented as though its unseen tail was sent.
func SelectObservationMaterial(d Dialogue, target string) (Dialogue, MaterialAssessment) {
	assessment := MaterialAssessment{Kind: "unknown", TotalLineCount: len(d.Lines)}
	unique := map[string]bool{}
	chosen := map[int]bool{}
	remaining := MaxDialogBaselineRunes
	add := func(line DialogueLine) {
		if chosen[line.Index] {
			return
		}
		cost := utf8.RuneCountInString(fmt.Sprintf("[%d] %s: %s\n", line.Index, line.Speaker, line.Text))
		if cost > remaining {
			return
		}
		chosen[line.Index], remaining = true, remaining-cost
	}
	for _, line := range d.Lines {
		if line.Speaker == target {
			assessment.AuthorLineCount++
			unique[strings.Join(strings.Fields(line.Text), " ")] = true
			add(line)
		}
	}
	assessment.UniqueAuthorLineCount = len(unique)
	// The nearest preceding turn supplies the question or situation; the
	// following turn supplies the response. Neither displaces selected speech.
	for position, line := range d.Lines {
		if line.Speaker != target || !chosen[line.Index] {
			continue
		}
		if position > 0 {
			add(d.Lines[position-1])
		}
		if position+1 < len(d.Lines) {
			add(d.Lines[position+1])
		}
	}
	selected := Dialogue{}
	for _, line := range d.Lines {
		if chosen[line.Index] {
			selected.Lines = append(selected.Lines, line)
			if line.Speaker == target {
				assessment.SelectedAuthorCount++
			}
		}
	}
	assessment.SelectedLineCount = len(selected.Lines)
	assessment.Truncated = len(selected.Lines) != len(d.Lines)
	return selected, assessment
}

// UniqueQuoteIndices keeps one occurrence of each quoted text, in model order,
// and only indices that exist in the material actually delivered to extraction.
func UniqueQuoteIndices(d Dialogue, indices []int) []int {
	seen := map[string]bool{}
	out := make([]int, 0, len(indices))
	for _, idx := range indices {
		line, ok := d.Line(idx)
		if !ok {
			continue
		}
		key := strings.Join(strings.Fields(line.Text), " ")
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, idx)
	}
	return out
}

// RestrictMaterialClaims keeps speech observations for unverified or literary
// material. Only a conversation assessment can support interaction-axis claims;
// even then the profile describes the observed corpus, not a person's identity.
func RestrictMaterialClaims(out PreparationOutput) (PreparationOutput, []DroppedClaim) {
	if !slices.Contains([]string{"conversation", "lyrics", "scripted", "mixed", "unknown"}, out.Material.Kind) {
		out.Material.Kind = "unknown"
	}
	if out.Material.Kind == "conversation" {
		return out, nil
	}
	var dropped []DroppedClaim
	ids := make([]AxisID, 0, len(out.AxisLevels))
	for id := range out.AxisLevels {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	for _, id := range ids {
		if strings.HasPrefix(string(id), "P") {
			delete(out.AxisLevels, id)
			out.UnknownAxes = append(out.UnknownAxes, id)
			dropped = append(dropped, DroppedClaim{Kind: "axis", Detail: string(id), Reason: "material does not establish conversational interaction or personality"})
		}
	}
	utterances := make([]PreparationUtterance, 0, len(out.Utterances))
	for _, u := range out.Utterances {
		if u.Scope != "speech" {
			dropped = append(dropped, DroppedClaim{Kind: "utterance", Detail: u.Text, Reason: "only speech observations are supported by this material"})
			continue
		}
		utterances = append(utterances, u)
	}
	out.Utterances = utterances
	slices.Sort(out.UnknownAxes)
	out.UnknownAxes = slices.Compact(out.UnknownAxes)
	return out, dropped
}

// HasUsefulObservations reports whether extraction retained an evidenced manner
// observation or a catalogue axis/rule. Quotes alone are examples, not a profile.
func HasUsefulObservations(out PreparationOutput) bool {
	if len(out.Utterances) > 0 {
		return true
	}
	for _, axis := range out.AxisLevels {
		if axis.Level > 0 || len(axis.Rules) > 0 {
			return true
		}
	}
	return false
}
