package threadcore

// ContextNeed names the history an attempt needs. The adapter loads it: every
// message of the thread up to and including UpToEventID, and the completed
// rounds of the unit before MaxRound. A later block extends it for work units.
type ContextNeed struct {
	ThreadID    string
	UpToEventID string
	MaxRound    int
}
