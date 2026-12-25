// Package clisupporttest derives the CLI versions a test needs from the versions of the registry, so that raising a
// supported version does not require editing the test. Only tests import it.
package clisupporttest

import (
	"fmt"
	"strconv"
	"strings"
)

// NextPatch is the version one patch above version.
func NextPatch(version string) string {
	v := parts(version)
	return join(v[0], v[1], v[2]+1)
}

// NextMinor is the first version of the minor release after version.
func NextMinor(version string) string {
	v := parts(version)
	return join(v[0], v[1]+1, 0)
}

// NextMajor is the first version of the major release after version.
func NextMajor(version string) string { return join(parts(version)[0]+1, 0, 0) }

// Below is the closest older version of the same major release: one patch below version, or a late patch of the previous
// minor release when version has no patch. It panics on x.0.0, which has none.
func Below(version string) string {
	switch v := parts(version); {
	case v[2] > 0:
		return join(v[0], v[1], v[2]-1)
	case v[1] > 0:
		return join(v[0], v[1]-1, 999)
	}
	panic("clisupporttest: no older version of the same major release than " + version)
}

func join(major, minor, patch int) string { return fmt.Sprintf("%d.%d.%d", major, minor, patch) }

func parts(version string) [3]int {
	var out [3]int
	fields := strings.Split(version, ".")
	if len(fields) != len(out) {
		panic("clisupporttest: not x.y.z: " + version)
	}
	for i, field := range fields {
		n, err := strconv.Atoi(field)
		if err != nil {
			panic("clisupporttest: not x.y.z: " + version)
		}
		out[i] = n
	}
	return out
}
