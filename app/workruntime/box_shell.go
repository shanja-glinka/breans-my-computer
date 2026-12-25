package workruntime

import (
	"context"
	"errors"
	"strings"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
)

// Reasons the folder is refused to a shell.
const (
	// ShellFolderUnavailable is a folder the resource does not admit.
	ShellFolderUnavailable = "folder_unavailable"
	// ShellWorkUnknown is a work this core does not know.
	ShellWorkUnknown = "workspace_unavailable"
)

// ShellGrant is the answer to the host's request to take the folder for a shell: whether it is granted, why not, the generation of the resource
// the grant was made under and the state of the reserve (an old reserve of the same id answers with its own state).
type ShellGrant struct {
	Granted    bool
	Reason     string
	Generation int64
	State      string
}

// ShellReserve takes the folder of the work for a shell the host is about to start (D-143, r4 and r5). Under the lock of the repository it checks that
// the folder is admitted and writes the reserve; from then on a release is refused until the host reports the outcome. A repeat of the id
// answers with the reserve as it stands, so a lost answer is asked again safely.
func (uc *BoxResources) ShellReserve(ctx context.Context, workID, id, session, tmux string) (ShellGrant, error) {
	st, err := uc.state(ctx, workID)
	if errors.Is(err, workstate.ErrUnknownWork) {
		return ShellGrant{Reason: ShellWorkUnknown}, nil
	}
	if err != nil {
		return ShellGrant{}, err
	}
	unlock := uc.lock(repoOf(st))
	defer unlock()
	if st, err = uc.state(ctx, workID); err != nil {
		return ShellGrant{}, err
	}
	res, err := uc.book.ShellReserves(ctx, workID)
	if err != nil {
		return ShellGrant{}, err
	}
	for _, r := range res {
		if r.ID == id {
			return ShellGrant{Granted: r.State == workstate.ShellReserved || r.State == workstate.ShellLive, Generation: r.Generation, State: r.State}, nil
		}
	}
	if err := uc.CheckFolder(ctx, workID); err != nil {
		if errors.Is(err, ErrFolderGate) {
			return ShellGrant{Reason: ShellFolderUnavailable}, nil
		}
		return ShellGrant{}, err
	}
	gen := int64(0)
	if st.Resource != nil {
		gen = st.Resource.Generation
	}
	if err := uc.book.PutShellReserve(ctx, workID, workstate.ShellReserve{ID: id, Session: session, Tmux: tmux, Generation: gen, State: workstate.ShellReserved, AtMs: nowMs(uc.clock)}); err != nil {
		return ShellGrant{}, err
	}
	return ShellGrant{Granted: true, Generation: gen, State: workstate.ShellReserved}, nil
}

// ShellSettle records an outcome the host reports for a reserve: live (the shell was started), closed (it ended), cancelled (the start did not
// take place) or unknown (the host lost the outcome). A reserve the core withdrew stays revoking when the host reports live, and the answer
// says so, so the host stops the shell it started and then reports closed. Closed and cancelled remove the reserve. The answer is the state
// the reserve has now, empty when it is gone.
func (uc *BoxResources) ShellSettle(ctx context.Context, workID, id, outcome string) (string, error) {
	res, err := uc.book.ShellReserves(ctx, workID)
	if err != nil {
		return "", err
	}
	var cur *workstate.ShellReserve
	for i := range res {
		if res[i].ID == id {
			cur = &res[i]
		}
	}
	if cur == nil {
		return "", nil
	}
	switch outcome {
	case workstate.ShellClosed, workstate.ShellCancelled:
		return "", uc.book.DeleteShellReserve(ctx, workID, id)
	case workstate.ShellLive:
		if cur.State == workstate.ShellRevoking {
			return cur.State, nil
		}
		cur.State = workstate.ShellLive
	case workstate.ShellUnknown:
		if cur.State == workstate.ShellRevoking {
			return cur.State, nil
		}
		cur.State = workstate.ShellUnknown
	default:
		return cur.State, errors.New("workruntime: unknown shell outcome")
	}
	cur.AtMs = nowMs(uc.clock)
	return cur.State, uc.book.PutShellReserve(ctx, workID, *cur)
}

// ShellState returns the state of a reserve, empty when it is gone; the host asks before it creates its tmux session and right after.
func (uc *BoxResources) ShellState(ctx context.Context, workID, id string) (string, error) {
	res, err := uc.book.ShellReserves(ctx, workID)
	if err != nil {
		return "", err
	}
	for _, r := range res {
		if r.ID == id {
			return r.State, nil
		}
	}
	return "", nil
}

// ShellRevoke withdraws the grants of a work that are not settled: a reserved or live shell becomes revoking and the host answers by cancelling
// the start or by stopping the shell. The reserve is removed only by that answer.
func (uc *BoxResources) ShellRevoke(ctx context.Context, workID string) error {
	res, err := uc.book.ShellReserves(ctx, workID)
	if err != nil {
		return err
	}
	for _, r := range res {
		if r.State == workstate.ShellReserved || r.State == workstate.ShellLive {
			r.State = workstate.ShellRevoking
			if err := uc.book.PutShellReserve(ctx, workID, r); err != nil {
				return err
			}
		}
	}
	return nil
}

// ShellReport adds the shells the host found by their tmux names that the core has no reserve for, as live: a lost message never lets a
// release pass over a shell that exists. It never removes a reserve. A name is the tmux session name of a shell of the work.
func (uc *BoxResources) ShellReport(ctx context.Context, workID string, tmuxNames []string) error {
	res, err := uc.book.ShellReserves(ctx, workID)
	if err != nil {
		return err
	}
	known := map[string]bool{}
	for _, r := range res {
		known[r.Tmux] = true
	}
	for _, name := range tmuxNames {
		if name == "" || known[name] || strings.ContainsAny(name, " \n") {
			continue
		}
		st, err := uc.state(ctx, workID)
		if err != nil {
			return err
		}
		gen := int64(0)
		if st.Resource != nil {
			gen = st.Resource.Generation
		}
		if err := uc.book.PutShellReserve(ctx, workID, workstate.ShellReserve{ID: "found-" + name, Tmux: name, Generation: gen, State: workstate.ShellLive, AtMs: nowMs(uc.clock)}); err != nil {
			return err
		}
	}
	return nil
}

// TerminalState tells how the terminal of the work stands for the owner who reads the warning before a release: unknown when a start has no known
// outcome (the one the owner may lift), open when a shell lives, starting when one is reserved or withdrawn and not settled, none otherwise.
func (uc *BoxResources) TerminalState(ctx context.Context, workID string) (string, error) {
	res, err := uc.book.ShellReserves(ctx, workID)
	if err != nil {
		return "", err
	}
	out := workbridgev1.BoxTerminalNone
	for _, r := range res {
		switch r.State {
		case workstate.ShellUnknown:
			return workbridgev1.BoxTerminalUnknown, nil
		case workstate.ShellLive:
			out = workbridgev1.BoxTerminalOpen
		case workstate.ShellReserved, workstate.ShellRevoking:
			if out == workbridgev1.BoxTerminalNone {
				out = workbridgev1.BoxTerminalStarting
			}
		}
	}
	return out, nil
}

// ShellClearUnknown is the owner's "the terminal is not running": the reserves whose outcome is unknown are removed. The owner answers for the
// shell not appearing. It returns how many it removed.
func (uc *BoxResources) ShellClearUnknown(ctx context.Context, workID string) (int, error) {
	res, err := uc.book.ShellReserves(ctx, workID)
	if err != nil {
		return 0, err
	}
	n := 0
	for _, r := range res {
		if r.State == workstate.ShellUnknown {
			if err := uc.book.DeleteShellReserve(ctx, workID, r.ID); err != nil {
				return n, err
			}
			n++
		}
	}
	return n, nil
}

// ShellsOf returns the reserves of the work that stop a release, for the state the owner reads.
func (uc *BoxResources) ShellsOf(ctx context.Context, workID string) ([]workstate.ShellReserve, error) {
	return uc.book.ShellReserves(ctx, workID)
}
