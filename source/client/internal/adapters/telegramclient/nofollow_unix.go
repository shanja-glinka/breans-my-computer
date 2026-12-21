//go:build unix

package telegramclient

import "syscall"

// openNoFollow refuses a symbolic link at the last element of a path on platforms that have O_NOFOLLOW.
const openNoFollow = syscall.O_NOFOLLOW
