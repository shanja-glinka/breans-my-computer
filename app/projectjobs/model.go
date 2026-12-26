package projectjobs

import (
	"context"
	"time"
)

// Kind is what a job does.
type Kind string

// The kinds of jobs.
const (
	KindPrepare Kind = "prepare"
	KindRun     Kind = "run"
	// KindCheck is the run that says whether the project works: the check of a result asks for it. Without a script it is the check the
	// project itself has.
	KindCheck Kind = "check"
	KindLook  Kind = "look"
)

// Request is a job as it was asked for; it never changes.
type Request struct {
	ID   int  `json:"id"`
	Kind Kind `json:"kind"`
	// Work is the work the copy belongs to, Folder the real path of the copy: both come from the computer, never from an agent.
	Work   string `json:"work"`
	Folder string `json:"folder"`
	// Write says the participant may change the folder. Own says no one else works in the copy, so what a run of a participant who
	// only reads leaves in it is taken back.
	Write bool `json:"write,omitempty"`
	Own   bool `json:"own,omitempty"`
	// Dir is a folder of the project from the top of the copy, Script the name of a script the project declares there.
	// An installation with a script runs that one, with the network of an installation.
	Dir    string `json:"dir,omitempty"`
	Script string `json:"script,omitempty"`
	Page   *Page  `json:"page,omitempty"`
	// Tree names the content of the copy a run or a check was asked for on, as [Outcome] names the one it was done on.
	Tree string `json:"tree,omitempty"`
	// ExecutionID is the attempt the job was asked for in, ItemID its task and Participant who asked. A job written before they were
	// kept has none: it is history and answers for no attempt.
	ExecutionID string    `json:"execution_id,omitempty"`
	ItemID      string    `json:"item_id,omitempty"`
	Participant string    `json:"participant,omitempty"`
	At          time.Time `json:"at"`
}

// Page is a look at the page Script serves.
type Page struct {
	Path   string `json:"path,omitempty"`
	Steps  []Step `json:"steps,omitempty"`
	Width  int    `json:"width,omitempty"`
	Height int    `json:"height,omitempty"`
}

// Step is one action on a page.
type Step struct {
	Do     string `json:"do"`
	Target string `json:"target,omitempty"`
	Value  string `json:"value,omitempty"`
}

// Status is where a job is.
type Status string

// The statuses of a job. A run whose script failed is done too: its exit code says so.
const (
	StatusQueued    Status = "queued"
	StatusAccepted  Status = "accepted"
	StatusRunning   Status = "running"
	StatusDone      Status = "done"
	StatusFailed    Status = "failed"
	StatusCancelled Status = "cancelled"
)

// Terminal reports a job that will not change any more.
func (s Status) Terminal() bool {
	return s == StatusDone || s == StatusFailed || s == StatusCancelled
}

// The reasons of a failed job beside the causes of package projectdeps.
const (
	ReasonInterrupted = "interrupted"
	// ReasonNotAccepted is of a cancelled job: its caller was told that the work core did not take it, so it never runs.
	ReasonNotAccepted  = "not_accepted"
	ReasonUnknown      = "unknown_script"
	ReasonNoProgram    = "no_program"
	ReasonServerExited = "server_exited"
	ReasonServerSilent = "server_silent"
	ReasonPage         = "page_failed"
	ReasonBroken       = "broken"
	// ReasonNoGuard says nothing on this computer keeps the code of the project away from the files of its owner, so nothing was run.
	ReasonNoGuard = "no_guard"
)

// The exit codes of "workcore project check" beside 0 and 1: who reads them is the check of a result (D-134), and neither of these two
// says that the project does not work.
const (
	// ExitNothingRan says there was nothing to run, or nothing could run here.
	ExitNothingRan = 3
	// ExitStillRuns says the check goes on; the same call later answers with its end.
	ExitStillRuns = 5
)

// Outcome is what a [Worker] made of a job.
type Outcome struct {
	// Reason is empty when the job was done; Detail adds words for the agent.
	Reason string `json:"reason,omitempty"`
	Detail string `json:"detail,omitempty"`
	// ExitCode and TimedOut are of the script of a run.
	ExitCode int  `json:"exit_code"`
	TimedOut bool `json:"timed_out,omitempty"`
	// Unprepared is the cause the dependencies are not installed for; ScriptsFailed says an installation script of a package failed.
	Unprepared    string `json:"unprepared,omitempty"`
	ScriptsFailed bool   `json:"scripts_failed,omitempty"`
	// Prepared names what is installed, for people.
	Prepared []string `json:"prepared,omitempty"`
	// Changed are the files of the project the job left changed; Restored are the ones it put back.
	Changed  []string  `json:"changed,omitempty"`
	Restored []string  `json:"restored,omitempty"`
	Page     *PageSeen `json:"page,omitempty"`
	// Tree names the content of the copy the job was done on; "" when the job changed a file of the project or git does not know the copy.
	Tree string `json:"tree,omitempty"`
	// Left says a process of the job did not end with it. Until it does the copy takes no other job.
	Left bool `json:"left,omitempty"`
}

// PageSeen is what a look saw.
type PageSeen struct {
	Title   string     `json:"title,omitempty"`
	Text    string     `json:"text,omitempty"`
	URL     string     `json:"url,omitempty"`
	Console []string   `json:"console,omitempty"`
	Steps   []StepSeen `json:"steps,omitempty"`
	Shot    bool       `json:"shot,omitempty"`
}

// StepSeen is the outcome of a step.
type StepSeen struct {
	OK   bool   `json:"ok"`
	Note string `json:"note,omitempty"`
}

// State is where a job is now.
type State struct {
	Status    Status    `json:"status"`
	StartedAt time.Time `json:"started_at,omitzero"`
	EndedAt   time.Time `json:"ended_at,omitzero"`
	// Stop asks the work core to end the job.
	Stop bool `json:"stop,omitempty"`
	// Mark is the word every process of the job carries in its environment: a process that left the group of the job is found by it.
	Mark string `json:"mark,omitempty"`
	Outcome
}

// Over reports a job that will not change any more and has left nothing running.
func (s State) Over() bool { return s.Status.Terminal() && !s.Left }

// Job is a request with its state.
type Job struct {
	Request Request
	State   State
}

// Files are the files a job leaves: its whole log, the picture of a page after the steps and the one of the page as it opened. Mark is
// the word its processes carry.
type Files struct{ Log, Shot, Cover, Mark string }

// Worker does a job in the process made for it. The end of ctx stops everything it started.
type Worker interface {
	Do(ctx context.Context, r Request, files Files) Outcome
}

// Standing is what the dependencies of a copy need now.
type Standing struct {
	// Need says an installation must run; otherwise the copy is as ready as it can be.
	Need bool
	// Cause says why the dependencies are not installed, one of the causes of package projectdeps; "" when they are.
	Cause string
}

// Readiness answers a turn that needs a copy.
type Readiness struct {
	// Waiting says the dependencies are being installed.
	Waiting bool
	Cause   string
}
