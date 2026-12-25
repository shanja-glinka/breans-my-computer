//go:build !unix

package hostworker

// readRegular reads nothing where a file cannot be opened without following links and without waiting: the repository of a
// box stays closed there and the roles read git through their tools.
func readRegular(string, int64) ([]byte, bool) { return nil, false }
