package main

import "golang.org/x/sys/unix"

// totalMemory is the memory of this computer in bytes, 0 when it is not told.
func totalMemory() uint64 {
	n, err := unix.SysctlUint64("hw.memsize")
	if err != nil {
		return 0
	}
	return n
}
