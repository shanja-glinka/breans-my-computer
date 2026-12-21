// Package user holds the domain model of the first slice: a person who signed
// in through an identity provider, the admission and role rules from
// decisions D-26 and D-97 (any verified address signs in pending; a bootstrap
// administrator needs a provider-owned address), and the session that keeps
// that person signed in.
//
// The package sits at the centre of the service. It depends only on the
// standard library, knows nothing about HTTP, SQL or logging, and reports every
// business outcome through the sentinel errors declared in errors.go.
package user
