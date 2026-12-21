package clisupport

import (
	"crypto/sha256"
	"encoding/hex"
	"path/filepath"
	"slices"
)

// ManagedDesktopRoleEnv marks invocations from the signed desktop wrapper of a product role.
const ManagedDesktopRoleEnv = "BREANS_DESKTOP_ROLE"

// MatchManagedDesktopRole reports whether argv uses the managed desktop marker or a known script, and whether both
// match the shipped command. The observation argument in argv[3] does not select the launcher.
func MatchManagedDesktopRole(argv []string) (marked, accepted bool) {
	if len(argv) < 3 || argv[0] != "node" || argv[1] != "-e" {
		return false, false
	}
	sha := sha256.Sum256([]byte(argv[2]))
	digest := hex.EncodeToString(sha[:])
	known := digest == managedDesktopTextSHA256 || digest == managedDesktopImageSHA256
	marker := len(argv) == 5 && argv[4] == managedDesktopMarker
	return known || marker, known && marker
}

// IsBoundManagedDesktopRole recognizes the known wrapper after the executor resolved its launcher.
func IsBoundManagedDesktopRole(argv []string) bool {
	if len(argv) != 5 || !filepath.IsAbs(argv[4]) || filepath.Base(argv[4]) != "hostworker" {
		return false
	}
	template := slices.Clone(argv)
	template[4] = managedDesktopMarker
	_, accepted := MatchManagedDesktopRole(template)
	return accepted
}

// IsManagedDesktopImageRole recognizes the exact shipped window capture template.
func IsManagedDesktopImageRole(argv []string) bool {
	_, accepted := MatchManagedDesktopRole(argv)
	if !accepted || argv[3] != "{window}" {
		return false
	}
	sum := sha256.Sum256([]byte(argv[2]))
	return hex.EncodeToString(sum[:]) == managedDesktopImageSHA256
}
