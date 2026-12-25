package orchestration

import (
	"context"

	orch "github.com/shanja-glinka/agent-threads/services/main/internal/domain/orchestration"
)

// WorkSessionProfileSource gives a host the worker profile snapshot one of its work sessions records: the resolved document
// and the values of the secrets the snapshot names (IMPL-059 B8c). The host calls it over its signed channel and keeps the
// answer in memory only.
type WorkSessionProfileSource interface {
	WorkSessionProfile(ctx context.Context, sessionID string, ref orch.WorkerProfileRef) (WorkSessionProfile, error)
}

// WorkSessionProfile is the answer of [WorkSessionProfileSource]: the snapshot reference, its resolved document and the raw
// values of its secrets, one per secret the snapshot records.
type WorkSessionProfile struct {
	Ref      orch.WorkerProfileRef
	Document orch.ResolvedWorkerProfile
	Secrets  []WorkSessionProfileSecret
}

// WorkSessionProfileSecret is one secret value of a worker profile snapshot, named by its id and version.
type WorkSessionProfileSecret struct {
	Secret orch.SecretRef
	Value  []byte
}
