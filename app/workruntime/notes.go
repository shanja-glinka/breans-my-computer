package workruntime

import (
	"regexp"
	"sync"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// capabilityReason matches the reason Core gives an attempt it holds because the computer lacks a capability its role
// needs (IMPL-067 B4 item 14): "capability_missing:" and the capability name, whose grammar is lower-case letters, digits
// and the characters . _ - :. It never holds a path.
var capabilityReason = regexp.MustCompile(`capability_missing:[a-z0-9._:-]{1,128}`)

// providerReason matches the reason Core gives an attempt it holds because the computer cannot run the provider of its
// participant now (IMPL-067 F-023): "provider_unavailable:" and the executor, a lower-case word.
var providerReason = regexp.MustCompile(`provider_unavailable:[a-z0-9_-]{1,64}`)

// budgetReason matches the reason Core gives a request of a service participant it holds because the daily budget of the
// service runs is used up (OQ-33): "service_budget_work:" or "service_budget_owner:" and the UTC moment, in the canonical
// RFC 3339 form to the second, at which the budget has a free place again. The moment is checked by work.ServiceBudgetHold.
var budgetReason = regexp.MustCompile(`service_budget_(?:work|owner):\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}Z`)

// Notes keeps, for each execution request the executor holds without accepting it, the reason it gave, so the state the
// owner reads can say why a running item waits, and the moment before which a request paused by the budget of the service
// runs is not sent again. It is in memory: a restart asks the executor again and learns the reason again. It is safe for
// concurrent use.
type Notes struct {
	mu     sync.Mutex
	reason map[string]string
	until  map[string]int64
}

// NewNotes returns an empty set of notes.
func NewNotes() *Notes { return &Notes{reason: map[string]string{}, until: map[string]int64{}} }

// PausedUntil returns the moment, in milliseconds, before which the execution request is not sent again, or 0 when none is
// noted.
func (n *Notes) PausedUntil(executionRequestID string) int64 {
	if n == nil {
		return 0
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.until[executionRequestID]
}

// Pause notes that the execution request is not sent again before untilMs; zero forgets the moment.
func (n *Notes) Pause(executionRequestID string, untilMs int64) {
	if n == nil {
		return
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	if untilMs <= 0 {
		delete(n.until, executionRequestID)
		return
	}
	n.until[executionRequestID] = untilMs
}

// Reason returns the reason noted for the execution request, or an empty string.
func (n *Notes) Reason(executionRequestID string) string {
	if n == nil {
		return ""
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.reason[executionRequestID]
}

// Set records the reason for the request, or forgets the request, its moment included, when reason is empty.
func (n *Notes) Set(executionRequestID, reason string) {
	if n == nil {
		return
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	if reason == "" {
		delete(n.reason, executionRequestID)
		delete(n.until, executionRequestID)
		return
	}
	n.reason[executionRequestID] = reason
}

// waitingReason returns the capability, provider or service budget reason of a submit the executor holds, from the report or
// from the error that carries it (a bridge returns a held submit as an error that wraps ErrNotAccepted and names the reason).
// A budget reason whose moment is not a canonical UTC time is none.
func waitingReason(reportReason string, err error) string {
	texts := []string{reportReason}
	if err != nil {
		texts = append(texts, err.Error())
	}
	for _, text := range texts {
		if m := capabilityReason.FindString(text); m != "" {
			return m
		}
		if m := providerReason.FindString(text); m != "" {
			return m
		}
		if m := budgetReason.FindString(text); m != "" {
			if _, ok := work.ServiceBudgetHold(m); ok {
				return m
			}
		}
	}
	return ""
}

// budgetPausedUntil returns the moment, in milliseconds, of the pause by the budget of the service runs that reason names
// (waitingReason), and false for any other reason.
func budgetPausedUntil(reason string) (int64, bool) {
	at, ok := work.ServiceBudgetHold(reason)
	if !ok {
		return 0, false
	}
	return at.UnixMilli(), true
}

// limitsReason matches the reason Core gives a request it holds because the limits of the provider of the computer are
// used up: "limits_exhausted:" and the UTC moment, in the canonical RFC 3339 form to the second, at which the nearest
// exhausted limit resets (IMPL-059 D4; Core passes no other form). It is a word of the platform and never text of an agent.
var limitsReason = regexp.MustCompile(`limits_exhausted:(\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}Z)(?:[^0-9A-Za-z]|$)`)

// limitsExhausted returns the moment the limits of the provider reset, in milliseconds, from the reason of a report or of
// the error that carries it. A reason that names no moment, or one that is not a valid UTC time in its canonical form,
// gives none: the host then holds nothing and the request waits as before.
func limitsExhausted(reportReason string, err error) (int64, bool) {
	m := limitsReason.FindStringSubmatch(reportReason)
	if m == nil && err != nil {
		m = limitsReason.FindStringSubmatch(err.Error())
	}
	if m == nil {
		return 0, false
	}
	at, perr := time.Parse(time.RFC3339, m[1])
	if perr != nil || at.UTC().Format(time.RFC3339) != m[1] {
		return 0, false
	}
	return at.UnixMilli(), true
}
