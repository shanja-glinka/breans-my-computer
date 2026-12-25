//go:build !linux && !darwin

package gitbox

import "io/fs"

// changeTime has no change time of an inode to give on this system; the witness then holds the time of modification only.
func changeTime(fs.FileInfo) (int64, bool) { return 0, false }
