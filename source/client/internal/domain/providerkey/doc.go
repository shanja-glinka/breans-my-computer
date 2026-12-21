// Package providerkey holds the rules of a user's own provider API key
// (IMPL-050 D-B, spec07 §2/§4/§7, PC-A01/PC-A09): supported providers,
// verification states, the requester's resource choice, cumulative token
// limits and safe projections. Plaintext keys appear only in the [Secret]
// value passed between the owner use cases and the cipher; no projection
// in this package contains them.
package providerkey
