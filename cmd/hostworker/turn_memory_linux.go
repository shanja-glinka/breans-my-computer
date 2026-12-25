package main

import "golang.org/x/sys/unix"

// totalMemory is the memory of this computer in bytes, 0 when it is not told.
func totalMemory() uint64 {
	var info unix.Sysinfo_t
	if err := unix.Sysinfo(&info); err != nil {
		return 0
	}
	return uint64(info.Totalram) * uint64(info.Unit) //nolint:unconvert // the width of a word differs by processor
}
