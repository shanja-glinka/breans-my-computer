package loopv1

// ToolTeamWork lets the owner's personal assistant start a work of a team by the owner's own request and tell how it goes (IMPL-122, D-224).
// It is optional in a frozen catalogue, so an input frozen before it stays complete.
const ToolTeamWork = "team_work"

// Operations of [ToolTeamWork].
const (
	// TeamWorkOptions lists the teams, the projects and the computers.
	TeamWorkOptions = "options"
	// TeamWorkStart starts a work.
	TeamWorkStart = "start"
	// TeamWorkAssemble has a team made for the owner's request; it starts the work by itself.
	TeamWorkAssemble = "assemble"
	// TeamWorkAnswer passes the owner's answer to the question of a team that is being made.
	TeamWorkAnswer = "answer"
	// TeamWorkStatus shows recent works and teams, or one owner's work by ID.
	TeamWorkStatus = "status"
	// TeamWorkKeep points to the owner button.
	TeamWorkKeep = "keep"
	// TeamWorkStop ends assembly or an active trial.
	TeamWorkStop = "stop"
	// TeamWorkUpdate passes the owner's current words to a work started from this chat.
	TeamWorkUpdate = "update"
	// TeamWorkStopWork proposes stopping one whole work. Only the owner can confirm it.
	TeamWorkStopWork = "stop_work"
)

// TeamWorkToolProfile allows personal messages and the placement used by a project choice (D-247).
func TeamWorkToolProfile(profile string) bool {
	return profile == ToolProfileText || profile == ToolProfileComputer || assignmentToolProfile(profile)
}

// Values of [TeamWorkFolder].Kind.
const (
	// TeamWorkFolderNew makes a new project folder on the computer.
	TeamWorkFolderNew = "new"
	// TeamWorkFolderSame goes on with the project of an earlier work.
	TeamWorkFolderSame = "same"
	// TeamWorkFolderChoose requests a folder from the owner.
	TeamWorkFolderChoose = "choose"
)

// TeamWorkFolder is the project folder of a work; absent makes a new one named after the work when the team works in a folder.
type TeamWorkFolder struct {
	Kind string `json:"kind"`
	// Name is the name of a new folder.
	Name string `json:"name,omitempty"`
	// WorkID is the earlier work of the project.
	WorkID string `json:"workId,omitempty"`
}

// TeamWorkArgs are the arguments of [ToolTeamWork].
type TeamWorkArgs struct {
	ProjectTeam bool            `json:"projectTeam,omitempty"`
	Job         bool            `json:"job,omitempty"`
	Op          string          `json:"op"`
	TeamID      string          `json:"teamId,omitempty"`
	Title       string          `json:"title,omitempty"`
	ComputerID  string          `json:"computerId,omitempty"`
	Folder      *TeamWorkFolder `json:"folder,omitempty"`
	// Finish asks the team to lead the project until its result is ready.
	Finish bool `json:"finish,omitempty"`
	// Note is what the assistant adds to the owner's words.
	Note string `json:"note,omitempty"`
	// SourcePosition is the bracket number of the owner's message that holds the request; the message of this turn when it is absent.
	SourcePosition int64 `json:"sourcePosition,omitempty"`
	// ID selects a work for status, update and stop_work, or a team request for answer, keep and stop.
	ID string `json:"id,omitempty"`
	// Text is the answer to a team being assembled. An update takes no model-supplied text.
	Text string `json:"text,omitempty"`
	// QuestionID binds an update that answers a specific question to the question just shown by status.
	QuestionID string `json:"questionId,omitempty"`
}

// Validate reports ErrInvalid unless the arguments carry one operation with only its own fields.
func (a TeamWorkArgs) Validate() error {
	if a.QuestionID != "" && (a.Op != TeamWorkUpdate || !assignmentID(a.QuestionID, 256)) {
		return ErrInvalid
	}
	switch a.Op {
	case TeamWorkUpdate, TeamWorkStopWork:
		if !assignmentID(a.ID, 128) || a != (TeamWorkArgs{Op: a.Op, ID: a.ID, QuestionID: a.QuestionID}) {
			return ErrInvalid
		}
		return nil
	case TeamWorkStatus:
		if a != (TeamWorkArgs{Op: a.Op, ID: a.ID}) || a.ID != "" && !assignmentID(a.ID, 128) {
			return ErrInvalid
		}
		return nil
	case TeamWorkOptions:
		if a != (TeamWorkArgs{Op: a.Op}) {
			return ErrInvalid
		}
		return nil
	case TeamWorkKeep, TeamWorkStop:
		if a.ID == "" || a != (TeamWorkArgs{Op: a.Op, ID: a.ID}) {
			return ErrInvalid
		}
		return nil
	case TeamWorkAnswer:
		if a.ID == "" || a.Text == "" || a != (TeamWorkArgs{Op: a.Op, ID: a.ID, Text: a.Text}) {
			return ErrInvalid
		}
		return nil
	case TeamWorkStart, TeamWorkAssemble:
		if a.Job && !a.ProjectTeam || a.ProjectTeam && (a.Op != TeamWorkAssemble || a.Folder == nil || a.Folder.Kind == TeamWorkFolderNew) {
			return ErrInvalid
		}
		if (a.Op == TeamWorkStart) != (a.TeamID != "") || a.Title == "" || a.SourcePosition < 0 || a.ID != "" || a.Text != "" {
			return ErrInvalid
		}
		if f := a.Folder; f != nil {
			switch f.Kind {
			case TeamWorkFolderNew:
				if f.WorkID != "" {
					return ErrInvalid
				}
			case TeamWorkFolderChoose:
				if !a.ProjectTeam || f.Name != "" || f.WorkID != "" {
					return ErrInvalid
				}
			case TeamWorkFolderSame:
				if f.WorkID == "" || f.Name != "" {
					return ErrInvalid
				}
			default:
				return ErrInvalid
			}
		}
		return nil
	}
	return ErrInvalid
}
