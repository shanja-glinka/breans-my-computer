//go:build !unix

package gitbox

import "io/fs"

// devIno has no identity of a file on this system.
func devIno(fs.FileInfo) (dev, ino uint64, ok bool) { return 0, 0, false }
