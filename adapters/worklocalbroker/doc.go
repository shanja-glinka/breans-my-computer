// Package worklocalbroker is the protected local lane between Workcore and the Host broker of one
// personal computer (IMPL-083 phase 4, design §4.2). The Host side serves Start, Status, WaitChanges, Cancel and
// Lease on a private Unix socket after a peer uid check, a bearer secret and request validation. The
// Workcore side is a client that accepts an answer only when it belongs to its request.
package worklocalbroker
