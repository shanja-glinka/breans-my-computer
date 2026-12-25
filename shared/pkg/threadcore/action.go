package threadcore

// ActionKind names what a unit of work does next.
type ActionKind string

// Action kinds.
const (
	// ActionNone means nothing is due yet: the unit still waits for active
	// attempts.
	ActionNone ActionKind = "none"

	// ActionLaunch means the unit starts attempts for the participants of
	// its Action.
	ActionLaunch ActionKind = "launch"

	// ActionFinish means the unit ends.
	ActionFinish ActionKind = "finish"
)

// Action is the decision a protocol takes for one unit of work. Participants
// holds the participant ids to launch in the order the caller gave them; it
// is non-nil when Kind is ActionLaunch.
type Action struct {
	Kind         ActionKind
	Participants []string
}

// Disposition tells how the result of a finished attempt is handled.
type Disposition string

// Dispositions of a finished attempt.
const (
	// DispositionJudge means the attempt is current and its output is
	// evaluated.
	DispositionJudge Disposition = "judge"

	// DispositionIgnore means the attempt is already terminal or its unit
	// was stopped, so nothing changes.
	DispositionIgnore Disposition = "ignore"

	// DispositionSupersede means the unit is no longer open, so the attempt
	// is recorded as cancelled and nothing is published.
	DispositionSupersede Disposition = "supersede"
)
