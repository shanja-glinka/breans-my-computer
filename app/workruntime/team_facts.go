package workruntime

import (
	"context"
	"path/filepath"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// ParticipantNames keeps the names of the participants of a work as its assembly brought them; the local work store implements it.
type ParticipantNames interface {
	ReplaceParticipantNames(ctx context.Context, workID string, names map[string]string) error
	ParticipantNames(ctx context.Context, workID string) (map[string]string, error)
}

// TeamStore is what the words of the team about itself are read from.
type TeamStore interface {
	ParticipantNames
	FolderReader
}

// teamFacts reads the names of the participants, the name of the project folder and what the computer ran in it for the turns that start (D-224, D-246). They help the team to speak
// with the owner and are never a condition of a turn: what cannot be read is left out.
func teamFacts(ctx context.Context, store TeamStore, read StackReader, runs ProjectRuns, workID string) work.TeamFacts {
	if store == nil {
		return work.TeamFacts{}
	}
	var out work.TeamFacts
	if names, err := store.ParticipantNames(ctx, workID); err == nil {
		out.Names = names
	}
	path, mode, found, err := store.Folder(ctx, workID)
	if err != nil || !found || path == "" || mode == workbridgev1.WorkspaceNone {
		return out
	}
	out.Runs = runFacts(runs, workID)
	if stack := read.inspect(path, true); stack != nil {
		out.Stack = &work.ProjectStack{Names: stack.Names, Runs: stack.Runs, Missing: stack.Missing}
	}
	if repo, _, ok := boxSource(path, workID); ok {
		path = repo
	}
	out.Folder = shownName(filepath.Base(path))
	return out
}

// WithTeam gives the schedule the names of the participants and of the project folder. It returns uc.
func (uc *Schedule) WithTeam(store TeamStore) *Schedule {
	uc.team = store
	return uc
}

// WithTeam gives the local lane of the representative the names of the participants and of the project folder. It returns uc.
func (uc *AssistantDispatch) WithTeam(store TeamStore) *AssistantDispatch {
	uc.team = store
	return uc
}

// WithStack sets the project stack reader for the turns the schedule starts. It returns the receiver.
func (uc *Schedule) WithStack(read StackReader) *Schedule {
	uc.stack = read
	return uc
}

// WithStack sets the project stack reader for the turns the local assistant starts. It returns the receiver.
func (uc *AssistantDispatch) WithStack(read StackReader) *AssistantDispatch {
	uc.stack = read
	return uc
}

// WithNames makes the registration keep the names its assembly carries. It returns uc.
func (uc *RegisterAssembly) WithNames(names ParticipantNames) *RegisterAssembly {
	uc.names = names
	return uc
}

// namesOf returns the names the assembly carries by participant id.
func namesOf(asm workbridgev1.AssemblyResponse) map[string]string {
	out := map[string]string{}
	for _, p := range asm.Participants {
		if p.Name != "" && len(p.Name) <= workbridgev1.MaxParticipantNameBytes {
			out[p.ParticipantID] = p.Name
		}
	}
	return out
}
