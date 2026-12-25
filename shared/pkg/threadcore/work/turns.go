package work

// serviceTurns returns how many attempts of the participant started inside the window that ends at nowMs (K89, K120).
// It counts every attempt of the participant whatever its item, as the cooperator and the ambient have no item of their
// own besides the coordination and the inbox. An attempt counts by StartedAtMs, as inboxTurns counts, so an attempt
// scheduled before the field existed (StartedAtMs zero) is not in the window.
func (s State) serviceTurns(participantID string, nowMs int64) int {
	n := 0
	for _, att := range s.Attempts {
		if att.ParticipantID == participantID && att.StartedAtMs > 0 && att.StartedAtMs > nowMs-InboxWindowMs {
			n++
		}
	}
	return n
}
