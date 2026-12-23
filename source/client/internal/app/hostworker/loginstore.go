package hostworker

import "context"

// The login folder store (IMPL-059, D-92 item 9) is the filesystem adapter in
// internal/adapters/loginfolder. This package depends on no adapter: the consumers
// below declare the narrow interfaces they use, with plain-type signatures.
// Credentials, which uses every login folder operation, composes them as
// CredentialFolders; the adapter is one type that satisfies all of them. Versions are the ids of the
// activated candidates, or the retired vault's version after a migration; "" means
// no login.

// LoginHomes resolves the CLI home that a turn or a work session of a principal
// runs in. An empty home means the owner's own login (a personal computer).
type LoginHomes interface {
	// Home returns the login folder of principal, created when missing.
	Home(ctx context.Context, principal string) (string, error)
}

// LoginVersions reports the active login version of a principal.
type LoginVersions interface {
	// Version returns the active login version of principal; "" means no login.
	Version(ctx context.Context, principal string) (string, error)
}

// LoginCandidates runs a login into a candidate home and makes it active or drops it.
type LoginCandidates interface {
	// NewCandidate opens a candidate home for a login of principal, and its version.
	NewCandidate(ctx context.Context, principal string) (home, version string, err error)
	// Activate makes the candidate version the active login of principal. found is false
	// when no complete candidate of that version exists for the principal. err reports a
	// failed write: a failure before the record is cleared leaves the previous login
	// unchanged; after it, the folder shows «no login» (no login).
	Activate(ctx context.Context, principal, version string) (found bool, err error)
	// Discard removes the candidate version of principal. A candidate the host cannot remove
	// is logged by the store and skipped: Discard returns nil, so it never blocks a login.
	Discard(ctx context.Context, principal, version string) error
}

// LoginShare holds a principal's folder shared for a read that runs its CLI there.
type LoginShare interface {
	// Share holds the folder shared; an activation waits until release is called.
	Share(ctx context.Context, principal string) (release func(), err error)
}

// LoginMigration moves a retired vault's login into a folder, once.
type LoginMigration interface {
	// Principals lists the principal ids the store serves, sorted.
	Principals() []string
	// NeedsMigration reports whether principal has no login record yet.
	NeedsMigration(ctx context.Context, principal string) (bool, error)
	// Migrate moves a retired vault's login into the folder of principal.
	Migrate(ctx context.Context, principal, version string, files map[string][]byte) (bool, error)
}

// LoginHolds keeps the durable recovery hold of a principal's folder (D-92 item 9): the
// fact that a CLI which used it has not been proven stopped, with the launcher units
// whose proof is owed. The hold survives a restart of the host worker.
type LoginHolds interface {
	// Hold records the unproven launcher units for principal, adding to an earlier hold. The
	// obligation also holds in memory when the write fails, and the error is returned.
	Hold(ctx context.Context, principal string, turns []string) error
	// Held reports whether principal is held and which obligations are owed a proof.
	Held(ctx context.Context, principal string) (turns []string, held bool, err error)
	// ClearHold removes the proven obligations only: ones added meanwhile stay, and the hold
	// is lifted when none remains.
	ClearHold(ctx context.Context, principal string, proven []string) error
}

// RecoveryGate refuses work on a principal's folder while it is under a recovery hold.
// [Credentials] implements it; a consumer that starts a CLI in the folder (a turn, a
// session, a login, a probe) or changes its login (an activation, a migration) asks it
// first.
type RecoveryGate interface {
	// Gate returns nil when principalID may use its folder, and [ErrRecoveryHold] while an
	// unproven stop still holds it. It asks the launcher for the missing proof first and
	// lifts the hold when the proof is complete.
	Gate(ctx context.Context, principalID string) error
}

// RecoveryHolder records an unproven stop. [Credentials] implements it.
type RecoveryHolder interface {
	// Unproven puts principalID under a recovery hold when err reports an unproven stop
	// ([ports.ErrCredentialRecovery]); any other error is ignored.
	Unproven(ctx context.Context, principalID string, err error)
}

// CredentialFolders is what [Credentials] needs of a shared host's login folders: the
// small interfaces above, composed for that one consumer.
type CredentialFolders interface {
	LoginHomes
	LoginVersions
	LoginCandidates
	LoginShare
	LoginHolds
}
