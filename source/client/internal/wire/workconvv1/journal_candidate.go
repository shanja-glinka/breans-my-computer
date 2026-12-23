package workconvv1

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workleasev1"
)

// JournalCandidateKind is the kind of the Workcore journal event that carries one assistant candidate to Core (IMPL-083 phase 4 P1). Core
// stages the candidate in the transaction that stores the event, and answers its receipt in the push.
const JournalCandidateKind = "assistant_publication"

// JournalCandidate is the versioned envelope of one candidate in its journal event. Core assigns the candidate its CandidateSeq; the
// computer sends it unassigned.
type JournalCandidate struct {
	wire.Header
	Candidate Candidate `json:"candidate"`
}

// journalCandidatePayload is the payload of the event: the empty changes of a transition, so Core reads the event as it reads any transition
// event, and the envelope in its member assistantPublication, which Core does not name among its changes.
type journalCandidatePayload struct {
	Items     []workbridgev1.PayloadItem     `json:"items"`
	Attempts  []workbridgev1.PayloadAttempt  `json:"attempts"`
	Messages  []workbridgev1.PayloadMessage  `json:"messages"`
	Questions []workbridgev1.PayloadQuestion `json:"questions"`
	Envelope  json.RawMessage                `json:"assistantPublication"`
}

// EncodeJournalCandidate returns the payload of the journal event that carries c. c is the candidate as Workcore holds it, with CandidateSeq 0.
func EncodeJournalCandidate(c Candidate) ([]byte, error) {
	if err := checkUnassigned(c); err != nil {
		return nil, err
	}
	envelope, err := json.Marshal(JournalCandidate{Header: wire.V1(), Candidate: c})
	if err != nil {
		return nil, err
	}
	return json.Marshal(journalCandidatePayload{
		Items: []workbridgev1.PayloadItem{}, Attempts: []workbridgev1.PayloadAttempt{},
		Messages: []workbridgev1.PayloadMessage{}, Questions: []workbridgev1.PayloadQuestion{}, Envelope: envelope,
	})
}

// DecodeJournalCandidate reads the candidate of the payload of a journal event of JournalCandidateKind. The envelope is read strictly: an
// unknown member, trailing data, a candidate that already has a CandidateSeq or one that is not valid is refused.
func DecodeJournalCandidate(payload []byte) (Candidate, error) {
	var p struct {
		Envelope json.RawMessage `json:"assistantPublication"`
	}
	if json.Unmarshal(payload, &p) != nil || len(p.Envelope) == 0 {
		return Candidate{}, workleasev1.ErrInvalid
	}
	dec := json.NewDecoder(bytes.NewReader(p.Envelope))
	dec.DisallowUnknownFields()
	var env JournalCandidate
	if err := dec.Decode(&env); err != nil {
		return Candidate{}, workleasev1.ErrInvalid
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return Candidate{}, workleasev1.ErrInvalid
	}
	if err := wire.CheckVersion(env.V); err != nil {
		return Candidate{}, err
	}
	if err := checkUnassigned(env.Candidate); err != nil {
		return Candidate{}, err
	}
	return env.Candidate, nil
}

// CandidateDigest returns the digest Core stores with a candidate: the digest of c with the placeholder sequence that Core's staging uses, so
// it is the same whichever sequence Core assigns. It must stay equal to the digest workprojection stores in StageCandidateIn.
func CandidateDigest(c Candidate) (string, error) {
	c.CandidateSeq = 1
	return workleasev1.DigestOf(c)
}

// checkUnassigned checks c as Core stages it: the sequence is still unassigned and the rest of the candidate is valid under the placeholder.
func checkUnassigned(c Candidate) error {
	shape := c
	shape.CandidateSeq = 1
	if c.CandidateSeq != 0 || !shape.Valid() {
		return workleasev1.ErrInvalid
	}
	return nil
}
