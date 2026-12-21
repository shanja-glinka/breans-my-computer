package orchestration

import (
	"context"
	"os"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/contextstate"
)

// NativeFiles is a stopped runtime's exact approved noncredential file set.
// Root is an owned descriptor supplied by the trusted process supervisor, never
// an untrusted provider path or a request to copy HOME. The consumer closes it.
type NativeFiles struct {
	Root  *os.Root
	Paths []string
}

// NativeFileSource is the optional trusted supervisor boundary for a verified
// native-files capability. Implementations must prove that every process using
// the source stopped, and return only the complete adapter-approved file set.
// A generic CLIExecutor or resume feature does not implement this contract.
// Existing official adapters intentionally have no such verified contract.
type NativeFileSource interface {
	NativeFiles(ctx context.Context, turn Turn, result TurnResult) (NativeFiles, error)
}

// NativeStateStore captures allowlisted stopped-runtime bytes and restores an
// integrity-verified artifact into a fresh child of a trusted destination FD.
// Inspect returns the sealed manifest of a trusted reference only after every
// byte matched its digest; it writes nothing. Restore rejects existing
// destinations, foreign bindings and any incomplete file set. No method
// authorizes a provider send or native prompt mode: the continuation decision
// is [contextstate.DecideContinuation]. Errors must leave previously published
// state intact; implementations serialize operations and never capture
// credentials or follow symlinks. A missing or tampered artifact is
// [contextstate.ErrNativeUnusable].
type NativeStateStore interface {
	Capture(ctx context.Context, binding contextstate.NativeBinding, files NativeFiles) (contextstate.NativeReference, error)
	Inspect(ctx context.Context, ref contextstate.NativeReference) (contextstate.NativeManifest, error)
	Restore(ctx context.Context, ref contextstate.NativeReference, binding contextstate.NativeBinding, parent *os.Root, child string) error
}
