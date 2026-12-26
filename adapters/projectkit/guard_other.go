//go:build !darwin && !linux

package projectkit

const runRoot = "/tmp"

func fenceProgram() string { return "" }

// wrap refuses: this system has no guard the program knows.
func (k *Kit) wrap(fence, command) (command, cage, error) { return command{}, cage{}, errUnguarded }

func developerBins() []string { return nil }

func developerEnv() []string { return nil }

func onlyOffers(string) bool { return false }
