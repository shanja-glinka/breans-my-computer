package variables

import "strconv"

// Failure explains a run without a usable result in words that are safe for
// the agent and the owner. It never holds a value or a raw system error.
type Failure struct {
	Reason string
	// StopUnconfirmed prevents acknowledging closure while descendants may still be alive.
	StopUnconfirmed bool
	// Output is the filtered text of a command that ran and failed.
	Output string
	// ExitCode is set only by a command that ran to its end.
	ExitCode int
}

// Exited describes a command that ended with a nonzero code.
func Exited(code int, output string) *Failure {
	return &Failure{Reason: "The command ran and ended with exit code " + strconv.Itoa(code) + ".", Output: output, ExitCode: code}
}

func (f *Failure) Error() string { return f.Reason }

// Text is the complete answer for the agent.
func (f *Failure) Text() string {
	if f.Output == "" {
		return f.Reason
	}
	return f.Reason + "\n\nOutput of the command:\n" + f.Output
}
