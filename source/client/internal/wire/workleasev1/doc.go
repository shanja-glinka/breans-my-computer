// Package workleasev1 defines the IMPL-083 phase 4 lease-control and local Work
// messages. Its validators check wire facts. Receivers also verify issuer,
// committed state, generations and proofs under their own locks.
package workleasev1
