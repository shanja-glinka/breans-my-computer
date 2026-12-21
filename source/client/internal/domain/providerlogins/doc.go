// Package providerlogins holds the pure rules of the provider logins of one personal computer (D-192): which login a turn
// starts on, when a limited login may be used again, how the typed outcome of an attempt changes a login's health, and how
// the owner's operations on the list apply. It reads no clock, environment, file or database; callers pass the time and
// the registry in, and every function returns a new registry instead of changing its input.
package providerlogins
