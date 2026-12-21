package hostjournal

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"time"

	orch "github.com/shanja-glinka/agent-threads/services/main/internal/domain/orchestration"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
)

// PersonalRoleToolOutcomeRefused and its siblings expose bounded terminal journal states.
const (
	PersonalRoleToolOutcomeRefused              = ports.PersonalRoleToolOutcomeRefused
	PersonalRoleToolOutcomePolicyUnavailable    = ports.PersonalRoleToolOutcomePolicyUnavailable
	PersonalRoleToolOutcomeAuthorityUnavailable = ports.PersonalRoleToolOutcomeAuthorityUnavailable
	PersonalRoleToolOutcomeCancelled            = ports.PersonalRoleToolOutcomeCancelled
	PersonalRoleToolOutcomeSucceeded            = ports.PersonalRoleToolOutcomeSucceeded
	PersonalRoleToolOutcomeFailed               = ports.PersonalRoleToolOutcomeFailed
	PersonalRoleToolOutcomeTimedOut             = ports.PersonalRoleToolOutcomeTimedOut
	PersonalRoleToolOutcomeStopUnproven         = ports.PersonalRoleToolOutcomeStopUnproven
)

type personalRoleToolAuditEntry struct {
	ID             string `json:"id"`
	Sequence       int64  `json:"sequence"`
	OwnerID        string `json:"ownerId"`
	RoleRevisionID string `json:"roleRevisionId"`
	ToolName       string `json:"toolName"`
	Fingerprint    string `json:"fingerprint"`
	Outcome        string `json:"outcome"`
	IntentAtMS     int64  `json:"intentAtMs"`
	FinishedAtMS   int64  `json:"finishedAtMs,omitempty"`
}

type personalRoleToolAuditLog struct {
	AttemptID string                       `json:"attemptId"`
	Fence     int64                        `json:"fence"`
	Calls     []personalRoleToolAuditEntry `json:"calls"`
}

func personalRoleToolAuditKey(attemptID string, fence int64) string {
	digest := sha256.Sum256([]byte(fmt.Sprintf("%s\x00%d", attemptID, fence)))
	return "personal-role-calls-" + hex.EncodeToString(digest[:]) + ".log"
}

// BeginPersonalRoleTool durably records a bounded call intent without command arguments or output.
// It requires an already dispatched attempt, and leaves the outcome unknown if the host stops before Finish.
func (j *Journal) BeginPersonalRoleTool(ctx context.Context, attemptID string, fence int64, ownerID, roleRevisionID, toolName, fingerprint string) (ports.PersonalRoleCallAudit, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if err := j.ready(ctx); err != nil {
		return ports.PersonalRoleCallAudit{}, err
	}
	if attemptID == "" || fence <= 0 || ownerID == "" || roleRevisionID == "" || toolName == "" || len(toolName) > 64 || len(fingerprint) != 64 {
		return ports.PersonalRoleCallAudit{}, errors.New("invalid personal role audit identity")
	}
	if _, err := hex.DecodeString(fingerprint); err != nil {
		return ports.PersonalRoleCallAudit{}, errors.New("invalid personal role tool fingerprint")
	}
	r, exists, err := j.read(attemptID, fence)
	if err != nil {
		return ports.PersonalRoleCallAudit{}, err
	}
	if !exists {
		return ports.PersonalRoleCallAudit{}, orch.ErrNotFound
	}
	if !r.Started {
		return ports.PersonalRoleCallAudit{}, errors.New("personal role audit precedes attempt dispatch")
	}
	for _, item := range r.Entries {
		if terminal(item.Receipt.Kind) {
			return ports.PersonalRoleCallAudit{}, orch.ErrStaleFence
		}
	}

	log, err := j.readPersonalRoleToolAudit(attemptID, fence)
	if err != nil {
		return ports.PersonalRoleCallAudit{}, err
	}
	sequence := int64(1)
	for _, item := range log.Calls {
		sequence = max(sequence, item.Sequence+1)
	}
	id := rand.Text()
	entry := personalRoleToolAuditEntry{
		ID: id, Sequence: sequence, OwnerID: ownerID, RoleRevisionID: roleRevisionID,
		ToolName: toolName, Fingerprint: fingerprint, Outcome: "unknown", IntentAtMS: time.Now().UTC().UnixMilli(),
	}
	log.Calls = append(log.Calls, entry)
	if err := j.savePersonalRoleToolAudit(log); err != nil {
		return ports.PersonalRoleCallAudit{}, err
	}
	return ports.PersonalRoleCallAudit{ID: id, Sequence: sequence}, nil
}

// FinishPersonalRoleTool records only a bounded terminal status; command arguments and output are never accepted or stored.
func (j *Journal) FinishPersonalRoleTool(ctx context.Context, attemptID string, fence int64, auditID, outcome string) error {
	j.mu.Lock()
	defer j.mu.Unlock()
	if err := j.ready(ctx); err != nil {
		return err
	}
	if attemptID == "" || fence <= 0 || auditID == "" || !validPersonalRoleOutcome(outcome) {
		return errors.New("invalid personal role audit outcome")
	}
	log, err := j.readPersonalRoleToolAudit(attemptID, fence)
	if err != nil {
		return err
	}
	for i := range log.Calls {
		if log.Calls[i].ID != auditID {
			continue
		}
		if log.Calls[i].Outcome != "unknown" {
			return errors.New("personal role audit call is already terminal")
		}
		log.Calls[i].Outcome = outcome
		log.Calls[i].FinishedAtMS = time.Now().UTC().UnixMilli()
		return j.savePersonalRoleToolAudit(log)
	}
	return orch.ErrNotFound
}

func validPersonalRoleOutcome(outcome string) bool {
	switch outcome {
	case PersonalRoleToolOutcomeRefused, PersonalRoleToolOutcomePolicyUnavailable, PersonalRoleToolOutcomeAuthorityUnavailable,
		PersonalRoleToolOutcomeCancelled, PersonalRoleToolOutcomeSucceeded, PersonalRoleToolOutcomeFailed,
		PersonalRoleToolOutcomeTimedOut, PersonalRoleToolOutcomeStopUnproven:
		return true
	default:
		return false
	}
}

func (j *Journal) readPersonalRoleToolAudit(attemptID string, fence int64) (personalRoleToolAuditLog, error) {
	name := personalRoleToolAuditKey(attemptID, fence)
	raw, err := j.root.ReadFile(name)
	if errors.Is(err, fs.ErrNotExist) {
		return personalRoleToolAuditLog{AttemptID: attemptID, Fence: fence}, nil
	}
	if err != nil {
		return personalRoleToolAuditLog{}, err
	}
	var log personalRoleToolAuditLog
	if err := json.Unmarshal(raw, &log); err != nil {
		return personalRoleToolAuditLog{}, err
	}
	if log.AttemptID != attemptID || log.Fence != fence {
		return personalRoleToolAuditLog{}, errors.New("personal role audit identity mismatch")
	}
	return log, nil
}

func (j *Journal) savePersonalRoleToolAudit(log personalRoleToolAuditLog) error {
	raw, err := json.Marshal(log)
	if err != nil {
		return err
	}
	name := personalRoleToolAuditKey(log.AttemptID, log.Fence)
	temporary := ".pending-personal-role-" + rand.Text()
	f, err := j.root.OpenFile(temporary, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer func() { _ = j.root.Remove(temporary) }()
	if err := f.Chmod(0o600); err != nil {
		_ = f.Close()
		return err
	}
	if _, err := f.Write(raw); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := j.root.Rename(temporary, name); err != nil {
		return err
	}
	return syncDirectory(j.root)
}
