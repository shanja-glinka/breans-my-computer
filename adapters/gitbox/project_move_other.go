//go:build !darwin && !linux

package gitbox

func moveProjectDirectory(string, string) error { return errProjectBoxUnsafe }
