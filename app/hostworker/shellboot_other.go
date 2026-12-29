//go:build !linux && !darwin

package hostworker

import (
	"errors"
	"time"
)

var errNoBootTime = errors.New("boot time of the system is not known")

// bootTime is not known on this system, so an intent that names no session stays unknown until the owner clears it.
func bootTime() (time.Time, error) { return time.Time{}, errNoBootTime }

// systemBootID remains stable when the wall clock changes.
func systemBootID() string {
	return ""
}
