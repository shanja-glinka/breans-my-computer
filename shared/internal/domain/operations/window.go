package operations

import (
	"math"
	"time"
)

// Window is an authoritative provider quota window, never inferred from token costs.
type Window struct {
	ID               string     `json:"id"`
	UsedPercent      float64    `json:"usedPercent"`
	RemainingPercent float64    `json:"remainingPercent"`
	ResetsAt         *time.Time `json:"resetsAt"`
	WindowMinutes    *int       `json:"windowMinutes"`
}

// NewWindow builds one normalized window. A share above 100 is a provider that went past its limit
// (the limit rule is "100 or more", IMPL-059 B12 H3), not a malformed answer: it is shown as fully
// used, so the window is kept and the principal check can see the limit is reached. Only a missing,
// negative or non-finite share is dropped.
func NewWindow(id string, used *float64, reset *time.Time, minutes *int) (Window, bool) {
	if used == nil || math.IsNaN(*used) || math.IsInf(*used, 0) || *used < 0 {
		return Window{}, false
	}
	share := min(*used, 100)
	return Window{ID: id, UsedPercent: share, RemainingPercent: 100 - share, ResetsAt: reset, WindowMinutes: minutes}, true
}
