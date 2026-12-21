package personalrelease

import (
	"fmt"
	"slices"
)

// Admit decides whether a verified candidate with the given serial may be installed. The rule is:
//
//   - a serial in rejected is refused with ErrRejected, even when it is also the pending serial;
//   - a serial above maxSerial is admitted;
//   - a serial equal to pending and not below maxSerial is admitted: the updater records the candidate's
//     serial as the maximum before it switches to the candidate, so a restart in the middle of a switch must
//     be able to finish it;
//   - any other serial is stale and returns ErrStale.
//
// maxSerial is the highest serial the client has installed or recorded for the feed origin the candidate comes from (D-175:
// the serial is kept per origin, so a computer can move between servers while a rollback within one server stays refused),
// rejected lists the serials of that origin that failed
// confirmation, and pending is the serial recorded for a switch in progress, or 0 when none is recorded.
// Admit does not read state; the caller passes what it stored.
func Admit(serial, maxSerial uint64, rejected []uint64, pending uint64) error {
	if slices.Contains(rejected, serial) {
		return fmt.Errorf("%w: serial %d", ErrRejected, serial)
	}
	if serial > maxSerial {
		return nil
	}
	if pending != 0 && serial == pending && serial >= maxSerial {
		return nil
	}
	return fmt.Errorf("%w: serial %d, installed %d", ErrStale, serial, maxSerial)
}
