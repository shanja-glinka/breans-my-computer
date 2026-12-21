// Package claudeoauth is the host's request to Claude's OAuth token endpoint: the refresh of the
// host-held login (IMPL-059 B2b-2). It is plain transport; the app decides what an answer means.
// The request carries the refresh token, so no redirect is ever followed: an answer that redirects
// is returned to the caller as it is and is treated as a failed refresh, never re-sent elsewhere.
package claudeoauth
