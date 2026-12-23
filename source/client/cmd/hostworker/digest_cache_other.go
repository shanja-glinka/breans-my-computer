//go:build !linux

package main

import (
	"os"
	"time"
)

// rootOnly knows no such file outside Linux, where every system host runs: the digest is read at every call.
func rootOnly(os.FileInfo) (string, time.Time, bool) { return "", time.Time{}, false }
