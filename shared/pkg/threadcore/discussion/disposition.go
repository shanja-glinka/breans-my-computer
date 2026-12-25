package discussion

import "github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore"

// Disposition decides what the result of an attempt in state attempt does when
// its cycle is in state state (D-42). An attempt that is already terminal, or a
// cycle that was stopped, changes nothing. A cycle that is no longer open
// supersedes the attempt: the attempt is recorded as cancelled and nothing is
// published. Any other result is judged.
func Disposition(attempt AttemptState, state State) threadcore.Disposition {
	switch {
	case attempt.IsTerminal(), state == StateStopped:
		return threadcore.DispositionIgnore
	case !IsOpen(state):
		return threadcore.DispositionSupersede
	default:
		return threadcore.DispositionJudge
	}
}
