package discussion

import "github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore"

// Admit decides whether ev opens a discussion cycle. The checks run in this
// order: an event of an epoch other than currentEpoch is stale and changes
// nothing (D-42); an event whose cycle already started is a replay; only an
// accepted human message starts a cycle (INV-05), so every other origin is
// rejected, and an event of another protocol is rejected too. Otherwise the
// event starts a cycle.
func Admit(ev threadcore.Event, currentEpoch int64, alreadyStarted bool) threadcore.Admission {
	switch {
	case ev.Epoch != currentEpoch:
		return threadcore.AdmissionStale
	case alreadyStarted:
		return threadcore.AdmissionReplay
	case ev.Origin != threadcore.OriginHuman, ev.Protocol != threadcore.ProtocolDiscussion:
		return threadcore.AdmissionRejected
	default:
		return threadcore.AdmissionStart
	}
}
