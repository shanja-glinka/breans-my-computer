// Package productmcp is the HostWorker adapter for the product's MCP over authenticated loopback Streamable HTTP for
// one attempt or interactive session. It serves the fixed typed product catalog on /mcp and, for a work session started
// with StartWorkServers, the external HTTP MCP servers of the worker profile on /mcp/workers/{name} with the same
// listener and token: the host terminates MCP there, forwards only allow-listed tools/list and tools/call to the
// upstream through platform/netguard, and keeps secret header values in memory. Current source/input authority belongs
// to the host and origin, never this server.
//
// Answers of an upstream server are masked for the values of its secret headers: as they are, and as hex, base64 (also
// inside a longer base64 text), percent-encoding and JSON escaping of the value (worker_forms.go), and when split between
// neighbouring string values of an answer (worker_redact.go). Values of at least 6 bytes are covered in every one of
// these forms, a base64 text around the value included at each of its three offsets. Not covered: values shorter than 6
// bytes are masked only as they are, splits shorter than 12 bytes are not joined, and any other transformation (double
// encoding, compression, encryption, a separator inside the value, a split across two answers) is outside what the host
// can see. The upstream is trusted not to do those; the mask is a guard against echo, not a defence against a hostile server.
//
// The product server also answers rich_check, the tool with which an agent checks the look of its message before it sends it
// (richcheckmcp, D-183 item 5): it reads nothing of the product, so it never reaches the origin or the read budget. For a turn
// with no catalog (the pool-setup cooperator, the role author, the reviewer of Work) StartRichCheck serves that one tool alone
// on a listener of its own: the same server in the mode with no read tool.
//
// The redaction of one answer is linear in its text and its matches, and it stops with the request: it looks at the
// handler context while it searches. An answer with more text or more matches than the redaction accepts to inspect is
// refused whole as upstream_too_large, and a tool listing never offers a name the redaction changed.
//
// Both listeners are stateless. The SDK ends a handler context only when the exchange ends normally, not when the
// client goes away; request_life.go ties it to the HTTP request, so an abandoned call releases its handler and its
// SDK connection at once.
package productmcp
