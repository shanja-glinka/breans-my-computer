// Package contract defines the result an agent must return for one turn
// (CONCEPT-OUTPUT, D-40): the pair of a public reply and a service position
// record, or an explicit abstention. It owns the JSON Schema the runner
// receives as outputSchema and the domain validation of the pair. It never
// rewrites a result; an invalid pair is reported with human-readable
// reasons so that the caller can request one corrected attempt.
package contract
