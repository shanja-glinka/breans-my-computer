// Package netguard is the outbound address policy: a machine may be dialed only at a public
// address. Loopback, private, link-local, documentation, NAT64 and other special ranges are
// refused, so a name that resolves to such an address is refused too. Every component that
// dials an address taken from a user or from configuration uses this package. It reads no
// environment; the development exception arrives as an argument.
package netguard
