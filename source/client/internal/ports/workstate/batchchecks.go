package workstate

import "context"

// BatchRunning is the state of a run of the checks of a batch that has begun and has not ended (IMPL-072 A6.4): the intent is kept
// before any program runs, so a run the computer did not finish is found after a restart.
const BatchRunning = "running"

// BatchToolOutcome is how one check of a batch ended: the role and the tool, the fingerprint the owner allowed, the outcome (an
// outcome of the checks of a batch of package work), the exit code, and whether the processes it left were stopped or could not be.
type BatchToolOutcome struct {
	Role, Tool, Digest, Outcome        string
	ExitCode                           int
	Leftover, StopFailed, StopUnproven bool
}

// BatchCheck is the record of one run of the checks of a batch (IMPL-072 A6, A7): the batch, the number of the run, its parts, the
// version (Digest, empty when none could be fixed), the state ([BatchRunning], an outcome, or stale once the version changed), the
// outcome of each check and the evidence the computer wrote, bound to that version. Every run of a batch has a record of its own, so
// the runs of a batch in a window are counted after a restart as well.
type BatchCheck struct {
	WorkID, BatchID, ParentItemID string
	// Run numbers the runs of the batch from 1; the journal of the work names each run by it.
	Run                   int64
	Parts                 []string
	Digest                string
	State                 string
	Tools                 []BatchToolOutcome
	Evidence              []string
	StartedAtMs, DoneAtMs int64
	// ChecksKey names the checks that ran and the owner's decision on each, so another set or decision is checked again.
	ChecksKey string
	// Summary is the one line of the outcome the journal and the signal carry; Journalled reports that the journal has it.
	Summary    string
	Journalled bool
	// LaunchingTool is the number (from 1) of the check of the run whose program is being started: it is kept before the program is
	// started and cleared once the group of the program is kept. A record that has it set, after a restart, may have a process whose
	// group nobody knows, so the groups it names prove nothing and the batch waits for the owner.
	LaunchingTool int
	// Groups are the process groups the programs of the run were started in, kept at the start of each program, before it is awaited.
	Groups []BatchGroup
	// StopUnproven reports that the computer could not prove that everything the run started was stopped (a program whose group could
	// not be emptied or stopped, or a run a restart found unfinished). While StopProvenAtMs is 0 no new run of the batch begins: the
	// old processes may still work in the same folder.
	StopUnproven bool
	// StopProvenAtMs is when every group of the run was found absent (kill(-pgid, 0) answered ESRCH), 0 while it is not proven.
	StopProvenAtMs int64
}

// BatchGroup is the process group of one program of a run: Pgid is its id, the number of its leader, and StartedAtMs the time the
// program was started.
type BatchGroup struct {
	Pgid        int
	StartedAtMs int64
}

// BatchCheckStore keeps the runs of the checks of the batches of the works of this computer.
type BatchCheckStore interface {
	// PutBatchCheck stores the run of a batch, replacing the record of the same batch and run.
	PutBatchCheck(ctx context.Context, c BatchCheck) error
	// BatchChecks returns the runs of a work, oldest first by the time they began and their number.
	BatchChecks(ctx context.Context, workID string) ([]BatchCheck, error)
}
