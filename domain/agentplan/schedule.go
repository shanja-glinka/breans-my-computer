// Package agentplan contains the calendar rules shared by the installed planning surfaces.
package agentplan

import (
	"strings"
	"time"
)

const (
	// Once is a single due time.
	Once = "once"
	// Repeat is a due time followed by a fixed interval after each dispatched turn.
	Repeat = "repeat"
	// Event waits for an explicit event before receiving a due time.
	Event = "event"
)

// Parse validates a local schedule and returns its first Unix millisecond or zero for an event.
func Parse(kind, at, eventKey string, interval, keyLimit int) (int64, bool) {
	if kind == Event {
		return 0, at == "" && interval == 0 && ValidKey(eventKey, keyLimit, false)
	}
	validOnce := kind == Once && interval == 0
	validRepeat := kind == Repeat && interval >= 15 && interval <= 365*24*60
	if eventKey != "" || !validOnce && !validRepeat {
		return 0, false
	}
	first, err := time.Parse(time.RFC3339Nano, at)
	if err != nil || first.UnixMilli() <= 0 || first.Nanosecond()%int(time.Millisecond) != 0 {
		return 0, false
	}
	return first.UnixMilli(), true
}

// ValidKey checks the bounded identifier alphabet for local plans and events.
func ValidKey(key string, limit int, allowEmpty bool) bool {
	return (key != "" || allowEmpty) && len(key) <= limit && strings.IndexFunc(key, func(c rune) bool {
		return !strings.ContainsRune("abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789._:-", c)
	}) == -1
}

// AfterTurn returns the next deadline of a repeating plan after a dispatched turn.
func AfterTurn(nowMS int64, intervalMinutes int) int64 {
	return nowMS + int64(intervalMinutes)*time.Minute.Milliseconds()
}
