//go:build !unix

package hostworker

import "errors"

// killMarked is not available off unix: the stop of the pane is all there is.
func killMarked(string) (int, error) { return 0, errors.New("process marks are not supported here") }
