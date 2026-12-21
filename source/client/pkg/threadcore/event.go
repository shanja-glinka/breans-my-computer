package threadcore

// Origin tells who produced an event.
type Origin string

// Origins of an event.
const (
	// OriginHuman marks an event produced by a person, such as an accepted human message.
	OriginHuman Origin = "human"

	// OriginAgent marks an event produced by an agent turn.
	OriginAgent Origin = "agent"

	// OriginSystem marks an event produced by the platform itself.
	OriginSystem Origin = "system"
)

// Event is one occurrence a protocol may admit. ID and ThreadID identify it,
// Protocol and Origin tell which protocol it is addressed to and who produced
// it, and Epoch tells whether it still belongs to the current state of the
// thread (actuality).
type Event struct {
	ID       string
	ThreadID string
	Protocol Protocol
	Origin   Origin
	Epoch    int64
}

// Admission is the decision a protocol takes for an event before any unit of
// work starts.
type Admission string

// Admissions of an event.
const (
	// AdmissionStart means the event opens a new unit of work.
	AdmissionStart Admission = "start"

	// AdmissionReplay means the event was already admitted, so admitting it again changes nothing.
	AdmissionReplay Admission = "replay"

	// AdmissionStale means the event belongs to an epoch other than the thread's current one and is ignored.
	AdmissionStale Admission = "stale"

	// AdmissionRejected means the protocol does not start work from the origin or protocol of the event.
	AdmissionRejected Admission = "rejected"
)
