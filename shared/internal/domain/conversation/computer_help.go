package conversation

import (
	"strings"
	"time"
	"unicode/utf8"
)

// ValidComputerHelp validates the model's entire bounded, closed help vocabulary.
func ValidComputerHelp(need, diagnosis, instruction string) bool {
	switch need {
	case "desktop_tool", "desktop_permission", "gui_session", "cli_missing", "provider_login", "other", "task", "role", "skill":
	default:
		return false
	}
	return utf8.ValidString(diagnosis) && utf8.ValidString(instruction) &&
		strings.TrimSpace(diagnosis) != "" && strings.TrimSpace(instruction) != "" &&
		utf8.RuneCountInString(diagnosis) <= 600 && utf8.RuneCountInString(instruction) <= 2000
}

// ComputerHelpEvidence contains facts proved by the host rather than a model or installer exit code.
type ComputerHelpEvidence struct {
	Installed, GUISession, CLIReady, LoginReady bool
	PermissionsChangedAt                        time.Time
	Checks                                      map[string]time.Time
}

// ComputerHelpSatisfied applies D-155 G5/G10 to one source. Unknown capabilities and old checks fail closed.
func ComputerHelpSatisfied(need string, required []string, requestedAt time.Time, e ComputerHelpEvidence) bool {
	switch need {
	case "desktop_tool":
		return e.Installed
	case "gui_session":
		return e.GUISession
	case "cli_missing":
		return e.CLIReady
	case "provider_login":
		return e.LoginReady
	case "desktop_permission":
		if !e.Installed || requestedAt.IsZero() {
			return false
		}
		// Accessibility is mandatory even if an older source omitted its capability list.
		if !e.Checks["accessibility"].After(requestedAt) || !e.Checks["accessibility"].After(e.PermissionsChangedAt) {
			return false
		}
		for _, capability := range required {
			if capability != "accessibility" && capability != "screen_recording" {
				return false
			}
			if !e.Checks[capability].After(requestedAt) || !e.Checks[capability].After(e.PermissionsChangedAt) {
				return false
			}
		}
		return true
	default:
		// In particular, other is never proof of readiness.
		return false
	}
}
