package workbridgev1

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

// CapabilityWorkProjectFolderV1 is announced by a computer whose work core prepares the project folder of a new work by itself
// (IMPL-122, D-224 item 3): a new folder with an empty history, or the project of an earlier work. Core hands a creation that asks for one
// only to such a computer; any other closes it as computer_outdated.
const CapabilityWorkProjectFolderV1 = "work_project_folder_v1"

// maxProjectFolderRunes bounds the name of a new project folder; the computer may add a number to it.
const maxProjectFolderRunes = 48

// creationFolderAnswer starts the id of the folder answer a computer sends for a folder it prepared itself: no question preceded it.
const creationFolderAnswer = "creation:"

// CreationFolderAnswerID is the id of the folder answer about the folder a computer prepared for the creation of the work.
func CreationFolderAnswerID(workID string) string { return creationFolderAnswer + workID }

// ProjectFolder is the folder the computer prepares for a new work before it builds it (D-224 item 3). A trial has its own source and attempt.
// No path is ever in it: the computer alone knows where the folder lies (D-113).
type ProjectFolder struct {
	// TrialOf selects a separate copy for a trial. It cannot be decoded as an ordinary project choice.
	TrialOf      string `json:"trialOf,omitempty"`
	TrialDraft   string `json:"trialDraft,omitempty"`
	TrialAttempt int32  `json:"trialAttempt,omitempty"`
	TrialSource  string `json:"trialSource,omitempty"`
	// Name is the wished name of a new project folder; a taken name gets a number.
	Name string `json:"name,omitempty"`
	// SameAsWorkID is the owner's earlier work on this computer whose project the new work goes on with, in a copy of its own.
	SameAsWorkID string `json:"sameAsWorkId,omitempty"`
}

// Set reports whether a folder is asked for.
func (f ProjectFolder) Set() bool { return f != ProjectFolder{} }

// Valid reports whether no folder is asked for, or exactly one with a clean name or a work id.
func (f ProjectFolder) Valid() bool {
	switch {
	case !f.Set():
		return true
	case f.TrialOf != "" || f.TrialAttempt != 0 || f.TrialDraft != "" || f.TrialSource != "":
		return f.Name == "" && f.SameAsWorkID == "" && ValidNoteWorkID(f.TrialOf) && ValidNoteWorkID(f.TrialDraft) && ValidNoteWorkID(f.TrialSource) && f.TrialAttempt > 0
	case f.SameAsWorkID != "":
		return f.Name == "" && ValidNoteWorkID(f.SameAsWorkID)
	}
	return f.Name == ProjectFolderName(f.Name)
}

// ProjectFolderName makes a folder name of a title in any language: letters, digits, spaces, hyphens and underscores stay, everything else
// becomes a space, and a title with nothing left gives "Project".
func ProjectFolderName(title string) string {
	clean := strings.Join(strings.Fields(strings.Map(func(r rune) rune {
		if r != utf8.RuneError && (unicode.IsLetter(r) || unicode.IsMark(r) || unicode.IsDigit(r) || r == '-' || r == '_') {
			return r
		}
		return ' '
	}, title)), " ")
	if runes := []rune(clean); len(runes) > maxProjectFolderRunes {
		clean = string(runes[:maxProjectFolderRunes])
	}
	if clean = strings.Trim(clean, " -_"); clean == "" {
		return "Project"
	}
	return clean
}
