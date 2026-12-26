package hostclient

import (
	"net/http"

	"github.com/google/uuid"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/hostv1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workfilesv1"
)

type personalSigner interface {
	PersonalRequestSigner
	WorkFileSigner
}

// ProcessSigner binds registrations, attempt calls and helper uploads to one start of a personal computer.
type ProcessSigner struct {
	signer personalSigner
	runID  string
}

// NewProcessSigner makes a fresh id for the lifetime of the program. It is never restored from disk.
func NewProcessSigner(signer personalSigner) (*ProcessSigner, error) {
	id, err := uuid.NewRandom()
	if err != nil {
		return nil, err
	}
	return &ProcessSigner{signer: signer, runID: id.String()}, nil
}

// Sign includes the process in the signed request target, which old servers already accept.
func (s *ProcessSigner) Sign(req *http.Request, route string) error {
	if route == hostv1.RouteClass && req.Method == http.MethodPost {
		s.bind(req)
	}
	return s.signer.Sign(req, route)
}

// SignStream binds only helper uploads. Ordinary Work files still require the exact registration.
func (s *ProcessSigner) SignStream(req *http.Request, route string, digest []byte) error {
	if route == workfilesv1.RouteClass && req.Method == http.MethodPut && req.URL.Query().Has(workfilesv1.QueryOrdinal) {
		s.bind(req)
	}
	return s.signer.SignStream(req, route, digest)
}

func (s *ProcessSigner) bind(req *http.Request) {
	q := req.URL.Query()
	q.Set("processRunId", s.runID)
	req.URL.RawQuery = q.Encode()
}
