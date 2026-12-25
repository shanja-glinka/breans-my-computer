//go:build darwin

package hostworker

import (
	"time"

	"golang.org/x/sys/unix"
)

// bootTime returns when the system was started, from kern.boottime.
func bootTime() (time.Time, error) {
	tv, err := unix.SysctlTimeval("kern.boottime")
	if err != nil {
		return time.Time{}, err
	}
	return time.Unix(int64(tv.Sec), 0), nil
}
