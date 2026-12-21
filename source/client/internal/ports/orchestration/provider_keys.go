package orchestration

import "context"

// ProviderKeyQuery identifies the requesting shared host's dispatched attempt
// whose selected route names a user's own provider key (IMPL-050 D-B).
type ProviderKeyQuery struct {
	HostID, AttemptID string
	Fence             int64
}

// ProviderKey is attempt-bound plaintext. Its formatting forms are redacted;
// only the CLI process environment of that attempt receives Secret.
type ProviderKey struct {
	Provider, Secret string
}

// String implements fmt.Stringer without the secret.
func (k ProviderKey) String() string { return "ProviderKey{" + k.Provider + ", [redacted]}" }

// GoString implements fmt.GoStringer without the secret.
func (k ProviderKey) GoString() string { return k.String() }

// ProviderKeyAuthority checks the live dispatched attempt, its fence, the
// shared (non-personal) host and the own-key selected route, and returns the
// exact held permit. Anything else is [orch.ErrStaleFence] or
// [orch.ErrPersonalWorkerDenied].
type ProviderKeyAuthority interface {
	AuthorizeProviderKey(context.Context, ProviderKeyQuery) (PermitRequest, error)
}

// ProviderKeyRevealer asks Core to repeat its permit, owner, generation and
// limit checks and disclose the key over the signed Orchestrator→Core pair.
type ProviderKeyRevealer interface {
	RevealProviderKey(context.Context, PermitRequest) (ProviderKey, error)
}

// ProviderKeySource is the host's client of the Orchestrator own-key route.
// It keeps no copy of the answer.
type ProviderKeySource interface {
	ProviderKey(ctx context.Context, attemptID string, fence int64) (ProviderKey, error)
}
