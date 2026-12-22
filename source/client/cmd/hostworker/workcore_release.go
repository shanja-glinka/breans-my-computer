//go:build !stand

package main

// standWorkCore is absent from every released program: the work core runs only after the check against its signed release.
func standWorkCore() (verify func() (string, error), env []string) { return nil, nil }
