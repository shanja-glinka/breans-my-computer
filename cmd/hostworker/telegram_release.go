//go:build !stand

package main

// standTelegram is absent from every released program: Telegram is the owner's own account.
func standTelegram() hostTelegram { return nil }
