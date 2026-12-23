// Package loginfolder is the filesystem store of the host worker's login folders
// (IMPL-059, D-92 item 9): one folder per principal, which is the CLI home of its turns
// and sessions, with candidate homes for logins and a version record. Every operation
// under the principal store runs through a handle opened on it (safefile.Dir), so no
// path inside the agent-writable folders is followed: a planted link never redirects a
// write, a create or a removal. The store root itself is created by path; it is
// admin-owned. The host worker's use cases reach the
// store only through their own narrow ports.
package loginfolder
