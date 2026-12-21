package roletoolexec

import (
	"fmt"
	"path/filepath"
	"slices"
)

func isDesktopSearch(argv []string) bool {
	return len(argv) >= 3 && filepath.Base(argv[0]) == "breans" && argv[1] == "desktop" && argv[2] == "search-input"
}

func checkDesktopSearchTemplate(template, argv []string) error {
	if !isDesktopSearch(argv) && !isDesktopSearch(template) {
		return nil
	}
	if !slices.Equal(template, []string{"breans", "desktop", "search-input", "{ref}", "{text}"}) {
		return fmt.Errorf("%w: a role tool may only use the typed desktop search input command", ErrTemplate)
	}
	return nil
}
