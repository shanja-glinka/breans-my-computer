package personalrelease

import (
	"fmt"
	"regexp"
)

// maxNameLength caps a payload file name; the longest hashed name the release builds uses fits well
// inside it.
const maxNameLength = 64

// hashSuffixLength is the number of sha256 hex digits that a hashed name carries.
const hashSuffixLength = 16

var (
	// baseNamePattern is the base of a payload name: lowercase letters and digits, joined by single hyphens.
	baseNamePattern = regexp.MustCompile(`^[a-z][a-z0-9]*(?:-[a-z0-9]+)*$`)
	// hashedNamePattern is a base followed by "-" and the first 16 hex digits of the content hash.
	hashedNamePattern = regexp.MustCompile(`^([a-z][a-z0-9]*(?:-[a-z0-9]+)*)-([0-9a-f]{16})$`)
	// sha256Pattern matches a sha256 digest written as 64 lowercase hex digits.
	sha256Pattern = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

// isPlainName reports whether name is one of the installer payload names that keep their plain form.
// Installers run them under fixed names, so they are not content-addressed.
func isPlainName(name string) bool {
	switch name {
	case "breans.sh", "install.sh", "shim.sh":
		return true
	default:
		return false
	}
}

// FinalName returns the name that a payload file with content hash sha256Hex must carry in a release.
// A plain base name gets the hash suffix, a plain installer name is kept, and a hashed name is kept only
// when its suffix matches the hash. Any other name, or a hashed name with another hash, is refused.
func FinalName(name, sha256Hex string) (string, error) {
	if !sha256Pattern.MatchString(sha256Hex) {
		return "", fmt.Errorf("%w: sha256 must be 64 lowercase hex digits", ErrInvalid)
	}
	if len(name) > maxNameLength {
		return "", fmt.Errorf("%w: file name longer than %d bytes", ErrInvalid, maxNameLength)
	}
	if isPlainName(name) {
		return name, nil
	}
	if m := hashedNamePattern.FindStringSubmatch(name); m != nil {
		if m[2] != sha256Hex[:hashSuffixLength] {
			return "", fmt.Errorf("%w: file name hash does not match the content", ErrInvalid)
		}
		return name, nil
	}
	if baseNamePattern.MatchString(name) {
		if len(name)+1+hashSuffixLength > maxNameLength {
			return "", fmt.Errorf("%w: file name longer than %d bytes once the hash is added", ErrInvalid, maxNameLength)
		}
		return name + "-" + sha256Hex[:hashSuffixLength], nil
	}
	return "", fmt.Errorf("%w: unsafe file name", ErrInvalid)
}

// validSHA256 reports whether text is a sha256 digest written as 64 lowercase hex digits.
func validSHA256(text string) bool {
	return sha256Pattern.MatchString(text)
}
