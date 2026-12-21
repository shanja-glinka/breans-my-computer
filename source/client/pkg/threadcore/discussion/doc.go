// Package discussion holds the pure round rules of the discussion protocol
// (CONCEPT-INTERACTION, D-39, D-40, D-42): the cycle states and the attempt
// states, the advancement from round to round, the launch set of a mutual
// round and the handling of a result that arrives after its cycle moved on.
// It is the single owner of these rules; the Core domain
// (internal/domain/cycle) delegates to it and keeps the Core-specific records
// around them.
//
// The package imports only the standard library and pkg/threadcore.
package discussion
