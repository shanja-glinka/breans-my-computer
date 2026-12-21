// Package threadcore is the protocol-neutral contract of the thread core of
// AFD. Protocol adapters share four parts of it:
//
//   - event admission: whether an event opens a unit of work, replays one
//     already started, is stale for the current epoch or is rejected (Event,
//     Admission);
//   - action choice: what a unit of work does next, launch attempts or finish
//     (Action);
//   - context need: which history an attempt loads (ContextNeed);
//   - result disposition: how the result of a finished attempt is handled
//     (Disposition).
//
// Protocol rules live in subpackages. The Core discussion protocol uses these
// values through pkg/threadcore/discussion now, and the host Work runtime
// adopts them in a later block.
//
// The package imports only the standard library. It never imports internal
// packages, SQL, HTTP or GraphQL code, environment access or a provider
// implementation.
package threadcore
