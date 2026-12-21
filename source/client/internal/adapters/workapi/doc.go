// Package workapi is the local socket transport of the Work core (IMPL-067 B2). The
// workcore serve process listens on one Unix socket in its data directory and answers
// one versioned JSON request per connection. The CLI and the MCP tool call the same
// operations through [Client] and never open the database. The server accepts a
// connection only from the uid that runs it (getpeereid on macOS, SO_PEERCRED on
// Linux), so the first slice serves the owner of the machine only.
package workapi
