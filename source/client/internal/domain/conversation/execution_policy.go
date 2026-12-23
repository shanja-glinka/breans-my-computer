package conversation

// ExecutionPolicy names how a conversation runs its agent turns (IMPL-083 phase 5, phase 2-2c). It is written once when the conversation is
// created and is not recomputed. There are exactly three named policies; the empty value and any other value are invalid, and
// [ParseExecutionPolicy] refuses them.
type ExecutionPolicy string

const (
	// PolicyLoopRequiredV1 runs every agent turn of an ordinary conversation on the assistant loop or refuses it; it never creates a
	// chat or session task.
	PolicyLoopRequiredV1 ExecutionPolicy = "loop_required_v1"
	// PolicyComputerSession is the policy of the computer's cooperator chat: its turns take the computer's main session route and
	// never the assistant loop.
	PolicyComputerSession ExecutionPolicy = "computer_session_v1"
	// PolicyWorkThread is the policy of a Work conversation. Its turns keep the routes a Work conversation has always had: it never
	// takes the assistant loop and no loop policy applies to it.
	PolicyWorkThread ExecutionPolicy = "work_thread_v1"
)

// ParseExecutionPolicy returns the named policy for a stored or created value. The empty value and any unnamed value are an
// [Invalid] error, so no conversation runs under a policy that is not named (fail closed).
func ParseExecutionPolicy(value string) (ExecutionPolicy, error) {
	switch p := ExecutionPolicy(value); p {
	case PolicyLoopRequiredV1, PolicyComputerSession, PolicyWorkThread:
		return p, nil
	}
	return "", Invalid("unknown execution policy: " + value)
}

// RequiresLoop reports whether the agent turns of this conversation must run on the assistant loop. Only loop_required_v1 does;
// the computer session and a Work thread never take the loop, and an unnamed policy never reaches a conversation because storage
// refuses it.
func (c Conversation) RequiresLoop() bool {
	return c.ExecutionPolicy == PolicyLoopRequiredV1
}
