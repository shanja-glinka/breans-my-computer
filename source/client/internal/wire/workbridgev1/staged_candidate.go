package workbridgev1

import "github.com/shanja-glinka/agent-threads/services/main/internal/wire/workleasev1"

// StagedCandidate is Core's receipt that it staged the candidate that the journal event at SourceSeq carried, under the private
// sequence CandidateSeq (IMPL-083 phase 4 P1, design §5.3 step 1). It names the candidate by its scope, its text and its digest, so the
// computer applies it only to the candidate it sent and never to another one.
type StagedCandidate struct {
	PublicationScope
	// SourceSeq is the seq of the journal event that carried the candidate.
	SourceSeq int64 `json:"sourceSeq"`
	// TextID is the text id of the candidate.
	TextID string `json:"textId"`
	// Digest is the digest of the candidate with its CandidateSeq left out, as Core stored it.
	Digest string `json:"digest"`
	// CandidateSeq is the private sequence Core assigned to the candidate.
	CandidateSeq int64 `json:"candidateSeq"`
}

// Validate checks the identity of one receipt without any other fact of the candidate.
func (s StagedCandidate) Validate() error {
	if !s.Valid() || s.SourceSeq < 1 || s.CandidateSeq < 1 || !workleasev1.ValidIDs(s.TextID) || !workleasev1.ValidDigest(s.Digest) {
		return workleasev1.ErrInvalid
	}
	return nil
}

// Matches reports whether the receipt is valid and names exactly the candidate with this scope, source seq, text and digest.
func (s StagedCandidate) Matches(scope PublicationScope, sourceSeq int64, textID, digest string) bool {
	return s.Validate() == nil && s.PublicationScope == scope && s.SourceSeq == sourceSeq && s.TextID == textID && s.Digest == digest
}
