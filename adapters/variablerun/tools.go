//go:build linux || darwin

package variablerun

import (
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

// homeTools lists the programs of version managers in the home folder. Only
// their bin and lib folders are opened: the settings beside them can hold the
// token of a package registry. The newest version goes first.
func homeTools(home string) (bins, reads []string) {
	if !filepath.IsAbs(home) {
		return nil, nil
	}
	home, err := filepath.EvalSymlinks(home)
	if err != nil {
		return nil, nil
	}
	for _, pattern := range []string{
		".nvm/versions/node/*", ".local/share/fnm/node-versions/*/installation",
		".local/share/mise/installs/node/*", ".local/share/mise/installs/python/*", ".pyenv/versions/*",
	} {
		found, _ := filepath.Glob(filepath.Join(home, pattern))
		slices.SortFunc(found, newer)
		for _, version := range found {
			// A link that leads elsewhere, such as an alias of a version, adds nothing.
			if resolved, err := filepath.EvalSymlinks(version); err != nil || resolved != version {
				continue
			}
			for _, part := range []string{"bin", "lib"} {
				at := filepath.Join(version, part)
				if info, err := os.Lstat(at); err != nil || !info.IsDir() {
					continue
				}
				reads = append(reads, at)
				if part == "bin" && !strings.Contains(at, ":") {
					bins = append(bins, at)
				}
			}
		}
	}
	return bins, reads
}

// newer orders version folders from the newest to the oldest.
func newer(a, b string) int {
	numbers := func(s string) (out []int) {
		for _, word := range strings.FieldsFunc(s, func(c rune) bool { return c < '0' || c > '9' }) {
			n, _ := strconv.Atoi(word)
			out = append(out, n)
		}
		return out
	}
	return slices.Compare(numbers(b), numbers(a))
}
