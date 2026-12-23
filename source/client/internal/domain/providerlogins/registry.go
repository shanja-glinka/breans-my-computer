package providerlogins

import (
	"errors"
	"maps"
	"time"
)

// MaxOps is the most owner operation results a registry keeps for replay.
const MaxOps = 32

// maxAttempts is how many attempt IDs a registry remembers, so that an outcome is applied once.
const maxAttempts = 64

// Outcome codes of an owner operation, as [OpResult.Outcome] carries them.
const (
	// OpApplied means the operation changed the list and raised the revision.
	OpApplied = "applied"
	// OpStaleRevision means the operation was built on an older list; the result carries the current revision.
	OpStaleRevision = "stale_revision"
	// OpRejected means the list cannot take the operation as sent, and the list did not change.
	OpRejected = "rejected"
	// OpStaleGeneration means the command was queued for another registration of the computer: the program on the computer started again
	// after it was queued. The list did not change; the window reads the computer again and the owner repeats (IMPL-087 live r3).
	OpStaleGeneration = "stale_generation"
	// OpFailed means the computer could not carry the operation out, such as a login command whose copy did not run with --version or a
	// list that could not be written. The list did not change; the computer's log names the cause (IMPL-087 live r3).
	OpFailed = "failed"
)

// Switch is the last change of login that the turns of one executor made, with its reason and the time it happened.
type Switch struct {
	From   string
	To     string
	Reason string
	At     time.Time
}

// OpResult is the recorded result of one owner operation, kept under its operation ID so that a repeated delivery returns
// the same answer without applying the operation again.
type OpResult struct {
	OperationID string
	Outcome     string
	Revision    int64
}

// Registry is the host's list of provider logins. Logins keep the priority order of each executor in their slice order;
// Health is keyed by login ID; LastSwitch is keyed by executor; Ops keeps the last [MaxOps] results. Revision rises with every
// applied list change. Registries are values: the functions of this package return a new one and never change their input.
type Registry struct {
	Revision   int64
	Logins     []Login
	Health     map[string]Health
	LastSwitch map[string]Switch
	// LastChosen is, per executor, the login the last turn selection chose, so that a choice of another login is recorded as a switch.
	LastChosen map[string]string
	// LastSucceeded is, per executor, the login whose turn completed last: the one the owner reads as «working» while it can run.
	LastSucceeded map[string]string
	Ops           []OpResult
	// Attempts are the attempt IDs of the outcomes this registry applied, the last maxAttempts of them, so that an outcome is applied
	// once also across a restart of the host.
	Attempts []string
	// Circles are the circles of logins of the turns under way, keyed by [CircleKey]: the logins each turn already left (D-192 item 13).
	// They live in the registry file, so a restart of the host does not send a turn back to a login it left.
	Circles map[string]Circle `json:",omitempty"`
}

// Op is one owner operation on the list of one executor, as the window sends it. ExpectedRevision is the revision the window
// read. Order lists the logins in their new priority; the logins it does not list keep their relative order after it.
// Disabled is the full set of disabled logins of the executor, so a login is enabled when it is not in it. Remove lists the
// logins to delete. AddCandidate, when set, adds a login the host has already checked; the domain enables it.
type Op struct {
	OperationID      string
	ExpectedRevision int64
	Executor         string
	Order            []string
	Disabled         []string
	Remove           []string
	AddCandidate     *Login
}

// errInvalid is the reason an operation is rejected; the caller sees only [OpRejected].
var errInvalid = errors.New("provider logins: operation rejected")

// clone returns a registry that shares no mutable storage with r.
func (r Registry) clone() Registry {
	out := Registry{
		Revision:      r.Revision,
		Logins:        append([]Login(nil), r.Logins...),
		Health:        make(map[string]Health, len(r.Health)),
		LastSwitch:    make(map[string]Switch, len(r.LastSwitch)),
		LastChosen:    make(map[string]string, len(r.LastChosen)),
		LastSucceeded: make(map[string]string, len(r.LastSucceeded)),
		Ops:           append([]OpResult(nil), r.Ops...),
		Attempts:      append([]string(nil), r.Attempts...),
		Circles:       make(map[string]Circle, len(r.Circles)),
	}
	for k, c := range r.Circles {
		c.Visited = append([]string(nil), c.Visited...)
		out.Circles[k] = c
	}
	maps.Copy(out.Health, r.Health)
	maps.Copy(out.LastSwitch, r.LastSwitch)
	maps.Copy(out.LastChosen, r.LastChosen)
	maps.Copy(out.LastSucceeded, r.LastSucceeded)
	return out
}

// healthOf returns the health that applies to login now: a record of another generation, or none, means unchecked.
func healthOf(reg Registry, l Login) Health {
	h, ok := reg.Health[l.ID]
	if !ok || h.Generation != l.Generation {
		return Health{Generation: l.Generation, State: StateUnchecked}
	}
	return h
}

// indexOf returns the position of the login with id in logins, or -1 when there is none.
func indexOf(logins []Login, id string) int {
	for i, l := range logins {
		if l.ID == id {
			return i
		}
	}
	return -1
}

// Announced is the login whose capabilities the host announces for executor: the first enabled login in priority order that
// the owner has not blocked with needs_login, needs_billing, needs_confirm or disabled. ok is false when there is none.
func Announced(reg Registry, executor string) (Login, bool) {
	for _, l := range reg.Logins {
		if l.Executor != executor || !l.Enabled {
			continue
		}
		if !blocked(healthOf(reg, l).State) {
			return l, true
		}
	}
	return Login{}, false
}

// Recheck returns the registry with the health of the login set to unchecked under its current generation, so that the next
// turn may run one trial on it. The revision does not change. ok is false when no login has that ID.
func Recheck(reg Registry, loginID string) (Registry, bool) {
	i := indexOf(reg.Logins, loginID)
	if i < 0 {
		return reg, false
	}
	l := reg.Logins[i]
	next := reg.clone()
	prev := healthOf(reg, l)
	next.Health[l.ID] = Health{Generation: l.Generation, State: StateUnchecked, ObservedAt: prev.ObservedAt}
	return next, true
}

// Apply applies one owner operation to the list of its executor and returns the new registry with the result it recorded.
// A repeated operation ID returns the result stored before and changes nothing. An ExpectedRevision that is not the current
// revision yields [OpStaleRevision] with the current revision. A list the operation would make invalid, such as a label that
// does not match the pattern, a repeated ID, more than [MaxLogins] logins, an unknown login or the removal of the default login,
// yields [OpRejected]. Only an
// applied operation raises the revision. An empty operation ID is rejected and not recorded.
func Apply(reg Registry, op Op) (Registry, OpResult) {
	next := reg.clone()
	if op.OperationID == "" {
		return next, OpResult{Outcome: OpRejected, Revision: reg.Revision}
	}
	for _, prev := range reg.Ops {
		if prev.OperationID == op.OperationID {
			return next, prev
		}
	}
	res := OpResult{OperationID: op.OperationID, Revision: reg.Revision}
	switch {
	case op.ExpectedRevision != reg.Revision:
		res.Outcome = OpStaleRevision
	default:
		logins, removed, err := applyList(reg.Logins, op)
		if err != nil {
			res.Outcome = OpRejected
			break
		}
		next.Logins = logins
		for _, id := range removed {
			delete(next.Health, id)
		}
		next.Revision++
		res.Outcome = OpApplied
		res.Revision = next.Revision
	}
	next.Ops = append(next.Ops, res)
	if n := len(next.Ops) - MaxOps; n > 0 {
		next.Ops = append([]OpResult(nil), next.Ops[n:]...)
	}
	return next, res
}

// applyList returns the login slice that results from op, with the IDs it removed, and errInvalid when op cannot apply. The
// logins of other executors keep their order and come first; the logins of op.Executor follow in their new order.
func applyList(logins []Login, op Op) ([]Login, []string, error) {
	if op.Executor == "" {
		return nil, nil, errInvalid
	}
	var others, mine []Login
	for _, l := range logins {
		if l.Executor == op.Executor {
			mine = append(mine, l)
		} else {
			others = append(others, l)
		}
	}
	removeSet := make(map[string]bool, len(op.Remove))
	for _, id := range op.Remove {
		// The default login, the program's own command, is the primary one: the owner may switch it off, never delete it (D-192 item 9).
		if i := indexOf(mine, id); i < 0 || removeSet[id] || mine[i].Kind == KindDefault {
			return nil, nil, errInvalid
		}
		removeSet[id] = true
	}
	var kept []Login
	var removed []string
	for _, l := range mine {
		if removeSet[l.ID] {
			removed = append(removed, l.ID)
			continue
		}
		kept = append(kept, l)
	}
	if op.AddCandidate != nil {
		c, err := checkCandidate(*op.AddCandidate, op.Executor, logins, kept)
		if err != nil {
			return nil, nil, err
		}
		kept = append(kept, c)
	}
	if len(kept) > MaxLogins {
		return nil, nil, errInvalid
	}
	if len(op.Order) > 0 {
		ordered, err := reorder(kept, op.Order)
		if err != nil {
			return nil, nil, err
		}
		kept = ordered
	}
	disabled := make(map[string]bool, len(op.Disabled))
	for _, id := range op.Disabled {
		if !hasLogin(kept, id) {
			return nil, nil, errInvalid
		}
		disabled[id] = true
	}
	for i := range kept {
		kept[i].Enabled = !disabled[kept[i].ID]
	}
	return append(others, kept...), removed, nil
}

// checkCandidate validates a login the host offers for adding and returns it enabled; kept are the logins of the executor
// that stay, and all is every login of the registry.
func checkCandidate(c Login, executor string, all, kept []Login) (Login, error) {
	if c.Executor != executor || !ValidID(c.ID) || !ValidLabel(c.Label) || !c.Kind.Valid() || c.Kind == KindDefault {
		return Login{}, errInvalid
	}
	if c.Generation < 1 || indexOf(all, c.ID) >= 0 || len(kept)+1 > MaxLogins {
		return Login{}, errInvalid
	}
	for _, l := range kept {
		if l.Label == c.Label {
			return Login{}, errInvalid
		}
	}
	c.Enabled = true
	return c, nil
}

// reorder returns kept in the order given by order followed by the logins order does not list, in their current order. An
// ID repeated in order, or one that is not among kept, makes the order invalid.
func reorder(kept []Login, order []string) ([]Login, error) {
	seen := make(map[string]bool, len(order))
	ordered := make([]Login, 0, len(kept))
	for _, id := range order {
		i := indexOf(kept, id)
		if i < 0 || seen[id] {
			return nil, errInvalid
		}
		seen[id] = true
		ordered = append(ordered, kept[i])
	}
	for _, l := range kept {
		if !seen[l.ID] {
			ordered = append(ordered, l)
		}
	}
	return ordered, nil
}

// hasLogin reports whether logins contain a login with id.
func hasLogin(logins []Login, id string) bool {
	return indexOf(logins, id) >= 0
}
