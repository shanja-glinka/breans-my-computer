// Package producttools defines bounded origin-owned conversational reads.
// It grants no authority: every call is checked against the dispatched permit
// and pinned origin context before data is returned, including cache hits.
package producttools
