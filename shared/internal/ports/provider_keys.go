package ports

import (
	"context"
	"time"

	pk "github.com/shanja-glinka/agent-threads/services/main/internal/domain/providerkey"
	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/quota"
)

// ProviderKeys stores own provider keys as ciphertext with safe projections.
// Every method is owner-bound: another owner's id is [pk.ErrNotFound].
// Add returns [pk.ErrConflict] while the owner has a live key of that provider.
type ProviderKeys interface {
	AddProviderKey(ctx context.Context, k pk.Key, sealed pk.Sealed) (pk.Key, error)
	SealedProviderKey(ctx context.Context, ownerID, id string) (pk.Key, pk.Sealed, error)
	// RecordProviderKeyCheck stores a check result of the exact generation;
	// a newer generation or removed key returns [pk.ErrConflict]. A non-nil
	// resealed value replaces a ciphertext opened with a previous keyring key.
	RecordProviderKeyCheck(ctx context.Context, ownerID, id string, generation int64, v pk.Verification, resealed *pk.Sealed, now time.Time) (pk.Key, error)
}

// ProviderKeyRemoval erases a key's ciphertext and advances its generation in
// the authorization barrier shared with run admission, so no later dispatch
// reveals it. A repeated removal returns the removed projection.
type ProviderKeyRemoval interface {
	RemoveProviderKey(ctx context.Context, ownerID, id string, now time.Time) (pk.Key, error)
}

// ProviderKeySettings stores the owner's limits, default and per-container
// choices. Limits are nil for deployment defaults. ProviderResourceChoice
// reads the effective choice for a nil resource, removes the override for ""
// and stores any other value. Thread choices require the owner to read the thread; Messenger
// conversation access is checked by the caller.
type ProviderKeySettings interface {
	ProviderKeyOverview(ctx context.Context, ownerID string, now time.Time) (pk.Overview, error)
	SetProviderKeyPreferences(ctx context.Context, ownerID string, p ProviderKeyPreferences, now time.Time) (pk.Overview, error)
	ProviderResourceChoice(ctx context.Context, ownerID, origin, containerID string, resource *string, hostID string, now time.Time) (pk.Choice, error)
}

// ContainerOwnership answers who owns a thread or Messenger conversation: the
// owner pays its runs and alone chooses «my computer» for it (D-92 item 8). The
// actor must be able to read the container, otherwise the answer is
// [pk.ErrNotFound]; an owner that cannot be read is [pk.ErrUnavailable], never
// guessed.
type ContainerOwnership interface {
	ContainerOwner(ctx context.Context, actorID, origin, containerID string) (string, error)
}

// ProviderKeyPreferences changes the owner's limits and default resource.
// Nil fields keep their stored values; ResetDay/ResetMonth restore defaults.
type ProviderKeyPreferences struct {
	DayTokens, MonthTokens *int64
	ResetDay, ResetMonth   bool
	DefaultResource        *string
	PersonalChats          *string
}

// ProviderKeyReveals discloses the sealed key bound to one dispatched permit
// after repeating the permit, route, owner, generation and limit checks.
type ProviderKeyReveals interface {
	RevealProviderKey(ctx context.Context, permit quota.DispatchRequest, now time.Time) (pk.Key, pk.Sealed, error)
}

// ProviderKeyCipher seals keys under the separately configured keyring. Open
// reports current=false when a retained previous keyring key was used.
// Errors never contain key material.
type ProviderKeyCipher interface {
	Seal(plaintext, aad []byte) (pk.Sealed, error)
	Open(sealed pk.Sealed, aad []byte) (plaintext []byte, current bool, err error)
}

// ProviderKeyVerifier checks a key at its provider's fixed endpoint without
// inference (a model list). It always returns a valid safe result: network
// failure or a disabled check is [pk.StateUnverified], never an error text.
type ProviderKeyVerifier interface {
	VerifyProviderKey(ctx context.Context, provider string, secret pk.Secret) pk.Verification
}
