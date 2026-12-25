package main

import (
	"errors"
	"strings"
	"testing"

	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workv1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/workapi"
)

func TestProtectedParticipantRefusalsStayKnownAndDisconnectsStayUnknown(t *testing.T) {
	t.Parallel()
	call := ports.WorkParticipantCall{RequestID: "request#原+1"}
	for _, code := range []string{workv1.CodeFingerprintMismatch, workv1.CodeUnknownWork, workv1.CodeInvalidRequest, workv1.CodeRequestTooLarge, workv1.CodeUnknownOp, workv1.CodeUnauthorized, workv1.CodeUnsupportedContract} {
		response, known := participantRemoteRefusal(call, &workapi.RemoteError{Code: code, Message: "explicit protected-core refusal"})
		if !known || response.Status != "refused" || response.Effect != "none" || response.RequestID != call.RequestID || len(response.Recovery) == 0 {
			t.Fatalf("known refusal became an unknown transport outcome: %+v, %v", response, known)
		}
		if code == workv1.CodeFingerprintMismatch && (response.Code != "request_id_conflict" || response.Field != "request_id" || !strings.Contains(response.Recovery[0], "new request_id")) {
			t.Fatalf("conflict lost corrective receipt recovery: %+v", response)
		}
	}
	for _, err := range []error{errors.New("socket disconnected after commit"), &workapi.RemoteError{Code: workv1.CodeTimeout}, &workapi.RemoteError{Code: workv1.CodeInternal}} {
		if _, known := participantRemoteRefusal(call, err); known {
			t.Fatal("unproven outcome was declared effect none")
		}
	}
}
