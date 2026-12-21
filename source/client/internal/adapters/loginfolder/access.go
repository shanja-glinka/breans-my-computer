package loginfolder

import "context"

// Access gives the files that a login CLI created in a login folder the ownership the host
// and the agent share. On an isolated host the CLI runs as the agent user and writes its
// auth files 0600 in a folder the host only reaches through the agent's group; the host
// can neither read them (F2) nor, in the sticky folders of the store, replace them. The
// implementation is the root launcher's login-access command; the store calls it with
// the proof that the CLI which wrote the files has stopped.
type Access interface {
	// Normalize sets, for principal, the files of the candidate home candidate (a "login-"
	// version; the whole tree) or, with an empty candidate, the auth and config files at the
	// top of the principal's folder, to owner and group of the agent and mode 0660 (folders
	// 2770). It follows no link and refuses anything that is not a plain file or folder.
	Normalize(ctx context.Context, principal, candidate string) error
}
