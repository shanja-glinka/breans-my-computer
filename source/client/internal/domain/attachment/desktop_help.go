package attachment

import (
	"slices"
	"strings"
)

// DesktopSelectionTool is the Work-only tool that prepares an intentional screenshot crop.
const DesktopSelectionTool = "desktop_share_selection"

// DesktopSelectionPrefix identifies an attachment made from a selected region of a window.
const DesktopSelectionPrefix = "breans-desktop-selection-"

// IsDesktopSelection identifies an attachment by its reserved name.
func IsDesktopSelection(name string) bool {
	return strings.HasPrefix(name, DesktopSelectionPrefix) && strings.HasSuffix(name, ".png")
}

// IsPrivateDesktopArtifact identifies desktop attachments limited to the owner's private Work. The digest is not read: a
// selection is recognized by its reserved name alone.
func IsPrivateDesktopArtifact(name, _ string) bool {
	return IsDesktopSelection(name)
}

// IsDesktopSelectionCommand recognizes the reserved typed capture request template.
func IsDesktopSelectionCommand(argv []string) bool {
	return slices.Equal(argv, []string{"workcore", "doc", "desktop-selection", "{window}", "{x}", "{y}", "{width}", "{height}"})
}
