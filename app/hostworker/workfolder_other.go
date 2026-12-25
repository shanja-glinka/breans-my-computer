//go:build !unix

package hostworker

import "os"

// ownerOf cannot tell the owner on this system, so no folder passes.
func ownerOf(os.FileInfo) (int, bool) { return 0, false }
