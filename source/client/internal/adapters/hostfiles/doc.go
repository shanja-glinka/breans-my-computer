// Package hostfiles is the computer-side file store of a Work (IMPL-071, П7): the one canonical place of the bytes
// of attached files on the host worker's computer, the safe reader of a source file an agent names, the materializer
// that puts disposable copies into a turn's session, and the sweeper of the store.
//
// The agent of a turn runs as the same OS user as the host and controls every byte and every directory entry under the
// work folder and under the turn's session, before and during any host operation. The store directory itself is outside
// both roots and the agent cannot write there. So the package never resolves a path an agent can influence: a root is
// pinned once as a directory descriptor, every component is opened relative to the descriptor of its parent with
// O_NOFOLLOW, and every create, rename and unlink inside a session goes through descriptors too. A swap of a name for
// a symlink after a descriptor is held cannot redirect an operation that already holds the descriptor, and a swap before
// the operation is refused by O_NOFOLLOW.
//
// A Store owns its directory exclusively (an flock on a lock file for the Store's life), so one process holds one Store per
// directory and the in-process id locks suffice.
//
// Platform: darwin and linux (descriptor-relative syscalls, no-replace rename). Elsewhere every operation fails closed
// with ReasonUnsupported, as the box check of the host worker does.
package hostfiles
