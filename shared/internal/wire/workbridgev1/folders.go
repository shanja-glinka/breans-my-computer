package workbridgev1

import (
	"encoding/json"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
)

// Folder routes of IMPL-070 (D-127): the exchange through which the owner chooses the project folder of a work in the
// product. The owner's site asks Core, Core holds the question in memory only, and the computer fetches it with the
// poll below, serves it on its own disk and answers. The host side is formatted with the signed host id; Orchestrator
// forwards each call to the matching Core route with the Authority it built from the verified personal worker, and keeps
// nothing. A path or a directory name passes through this exchange and is stored nowhere (D-127 item 4).
const (
	HostFolderRequestsPathFormat = wire.MachinePathPrefix + "hosts/%s/work:folders"
	HostFolderAnswerPathFormat   = wire.MachinePathPrefix + "hosts/%s/work:folders:answer"

	FolderRequestsPath = wire.MachinePathPrefix + "work:folders"
	FolderAnswerPath   = wire.MachinePathPrefix + "work:folders:answer"
)

// Protocol capabilities of the folder exchange, announced by a computer whose work core runs (hostv1 capabilities).
const (
	// CapabilityWorkFolderUIV1 is announced by a computer that serves folder requests: it lists directories, creates one
	// and sets the folder of a work on the word of the owner's site. A computer without it keeps the terminal command.
	CapabilityWorkFolderUIV1 = "work_folder_ui_v1"
	// CapabilityWorkFolderDialogV1 is announced by a computer that can also open the system folder dialog of its desktop.
	CapabilityWorkFolderDialogV1 = "work_folder_dialog_v1"
	// CapabilityWorkFolderStackV1 is announced by a computer that can describe the stack of a requested folder.
	CapabilityWorkFolderStackV1 = "work_folder_stack_v1"
	// CapabilityWorkProjectBriefV1 identifies a computer that can describe a project without binding a work to it.
	CapabilityWorkProjectBriefV1 = "work_project_brief_v1"
	// CapabilityWorkBoxV1 is announced by a computer that can work in a box (IMPL-071 step P4): on a choose request with Box it makes a
	// git worktree of the chosen repository on a new branch and binds the work to it. A computer without it gets no such request.
	CapabilityWorkBoxV1 = "work_box_v1"
	// CapabilityWorkNoteV1 is announced by a computer whose work core keeps the note of every work in its folder and can continue a note
	// (IMPL-071 step Z7): it lists the notes of a folder in the answer to a listing, starts a box from the branch of a note and builds a work that
	// carries a note. A computer without it gets no field "continue from" and the interface does not offer it.
	CapabilityWorkNoteV1 = "work_note_v1"

	// CapabilityWorkResourcesV1 is announced by a computer whose work core keeps the copy of a project as a resource of the work (IMPL-071, D-143): it
	// takes the copy away and makes it again from its branch, gates the folder and reserves it for a terminal. Core hands the commands of
	// the resource only to a computer that announces it.
	CapabilityWorkResourcesV1 = "work_resources_v1"
	// CapabilityWorkDecisionsV1 is announced by a computer whose work core keeps the journal of the decisions of a work (IMPL-071, D-147): it knows the
	// actions note_decision and revise_decisions of the schema coop3, shows the journal to every participant, writes it into the note and carries it into a
	// work that continues the note. A computer without it keeps the cooperator prompt it had.
	CapabilityWorkDecisionsV1 = "work_decisions_v1"
	// CapabilityWorkProjectMemoryV1 is announced by a peer that supports continuing projects and their conditions (D-247, D-248).
	CapabilityWorkProjectMemoryV1 = "work_project_memory_v1"
	// CapabilityWorkEngineerV1 negotiates the engineer action contract and cooperator prompt.
	CapabilityWorkEngineerV1 = "work_engineer_v1"
	// CapabilityWorkOwnerSkillsV1 is announced by a computer that serves the participant catalog with owner_skills (D-251).
	CapabilityWorkOwnerSkillsV1 = "work_owner_skills_v1"
	// CapabilityWorkHandoffV1 is announced by a computer whose work core keeps the handoff of a task (IMPL-072, D-148): it knows the schemas v3 and
	// coop4, records the handoff a turn leaves and shows it to the next turn of the task, to the task that fixes its result and to the next turn of
	// the cooperator. A computer without it keeps the cooperator prompt it had.
	CapabilityWorkHandoffV1 = "work_handoff_v1"
	// CapabilityWorkTaskSessionV1 is announced by a computer that keeps the native session of a task (IMPL-072 A1, D-148): it holds one session root
	// with the CLI journal and a passport per task session, goes on in it only after the accepted turn the request names, and otherwise starts from
	// the whole Work data and says so.
	CapabilityWorkTaskSessionV1 = "work_task_session_v1"
	// CapabilityWorkSessionSettingsV1 is announced by a computer whose work core takes the memory of a task from Core (IMPL-072, D-148; review of 17
	// November): the budget of the session of a task, its warning and the settings of single participants, in the limits of the answer to a
	// registration and in configure_limits. A computer without it keeps the constants of before (128 000 tokens, 70%), drops the limits it does
	// not know from the answer and refuses configure_limits that names them, so Core applies the settings only for a computer that announced it.
	CapabilityWorkSessionSettingsV1 = "work_session_settings_v1"
	// CapabilityWorkResumeOnlyV1 is announced by a computer that keeps the session of a task (CapabilityWorkTaskSessionV1) and honours
	// [TaskSessionRun.ResumeOnly] (D-149): a turn of a deleted agent it cannot go on with in the native session is refused before the CLI is
	// called, never started from the whole input. Core refuses such a turn to a computer without it (agent_deleted).
	CapabilityWorkResumeOnlyV1 = "work_resume_only_v1"
	// CapabilityResumeAcrossModelsV1 identifies a verified executor that can resume with the successor model.
	CapabilityResumeAcrossModelsV1 = "resume_across_models_v1"
	// CapabilityWorkStopV1 is announced by a computer whose work core stops a whole work on OpStopWork (IMPL-072, P9: the owner deleted the
	// conversation of the work). Core hands the command out only to such a computer; to any other it stays queued as the head of its work until
	// the computer is updated, since an older core would refuse the unknown operation for good. The command never expires (Poll keeps it).
	CapabilityWorkStopV1 = "work_stop_v1"
	// CapabilityWorkRetryV1 is announced by a computer whose work core starts a failed task again on OpRetryItem (IMPL-119). Core refuses the
	// command for a computer without it (computer_outdated): an older core does not know the operation.
	CapabilityWorkRetryV1 = "work_retry_v1"
	// CapabilityWorkResultV1 is announced by a computer whose work core judges the result of a work and transfers, returns, shows and opens it at the
	// word of the owner (D-224 items 5 and 6). Core refuses the commands and the questions of the result for a computer without it (computer_outdated).
	CapabilityWorkResultV1 = "work_result_v1"
	// CapabilityWorkDueDutyV1 marks a managed Work core that applies OpDueDuty.
	CapabilityWorkDueDutyV1 = "work_due_duty_v1"
	// CapabilityWorkNativeDutyFenceV1 marks a core that checks a native grant deadline before applying the leased duty.
	CapabilityWorkNativeDutyFenceV1 = "work_native_duty_fence_v1"
	// CapabilityWorkExchangeCoreV1 names the exchange between the works of an owner on the computer (IMPL-072 A8). Core never names it in the answer to a
	// registration (coreCapabilitiesFor removes it): the audience of a work changes without a registration, so the exchange of a work is turned on and
	// off only by the answer of Core to work:exchange-audience (ExchangeAudiencePath), which reads the members of its conversation now (D-148 item 9).
	CapabilityWorkExchangeCoreV1 = "work_exchange_v1"
	// CapabilityWorkShellV1 is announced by a computer whose probe of the read-only terminal of a work passed on the binary of its
	// Codex CLI (IMPL-071 step Z5): tmux, `codex sandbox` and an interactive bash refused every write, the network and the secrets
	// of the program, and kept job control. A computer without it gets no work_shell_start command.
	CapabilityWorkShellV1 = "work_shell_v1"
)

// Bounds of the folder exchange.
const (
	// MaxFolderRequestsPerPoll bounds the requests one poll returns.
	MaxFolderRequestsPerPoll = 8
	// MaxFolderEntries bounds the directories one listing carries; it is workruntime.MaxBrowseEntries, which a test keeps equal.
	MaxFolderEntries = 50
	// MaxFolderNameBytes bounds a directory name, the name of a new directory and the display name of a folder.
	MaxFolderNameBytes = 255
	// MaxFolderPathBytes bounds a path a person typed, a directory the computer lists and a chosen path.
	MaxFolderPathBytes = 4096
	// MaxFolderDocs bounds the instruction files named for one directory.
	MaxFolderDocs = 16
	// MaxFolderReasonBytes bounds the reason word of a refusal.
	MaxFolderReasonBytes = 64
	// MaxFolderAnswerBytes bounds the encoded answer of one request.
	MaxFolderAnswerBytes = 128 << 10
	// MaxFolderTools bounds the tools one tools answer carries.
	MaxFolderTools = 256
	// MaxFolderBoxEntries bounds the top-level entries a box preview names; the rest is only counted in Total.
	MaxFolderBoxEntries = 20
	// FolderToolDigestChars is the length of the fingerprint prefix a tools answer carries.
	FolderToolDigestChars = 12
)

// Kinds of a folder request.
const (
	// FolderKindList lists the directories a typed path completes to (Input).
	FolderKindList = "list"
	// FolderKindCreate makes one new directory named Name inside the directory Parent.
	FolderKindCreate = "create"
	// FolderKindChoose sets the folder of the work to Path with Mode.
	FolderKindChoose = "choose"
	// FolderKindDialog opens the system folder dialog on the computer and sets the folder of the work to what the owner picks.
	FolderKindDialog = "dialog"
	// FolderKindTools asks which tools the roles of the work hold on this computer and what the owner decided on each (IMPL-070 B5b,
	// D-129 item 3). It only reads; the owner allows a tool on the computer, never through this exchange. It uses no field but WorkID.
	FolderKindTools = "tools"
	// FolderKindNote asks how the writing of the note of the work stands: when it was last written and the last failure (IMPL-071 step Z7). It
	// only reads and uses no field but WorkID. The answer is the NoteStatus of the work; a computer without CapabilityWorkNoteV1 is not asked.
	FolderKindNote = "note"
	// FolderKindBox asks what the release of the copy of the work would take away and how the terminal of the work stands (IMPL-071, D-143): the
	// warning the owner reads before the copy is removed. It only reads and uses no field but WorkID.
	FolderKindBox = "box"
	// FolderKindResult asks for the changes of the result of the work (D-224 item 5); Path, when set, is one file inside the project. It only reads.
	FolderKindResult = "result"
	// FolderKindResultShot asks for the picture of the page the last successful check of the team looked at. It only reads.
	FolderKindResultShot = "result_shot"
	// FolderKindProject describes an existing project or remembers the folder the owner selected for a team request.
	FolderKindProject = "project"
)

// Outcomes of a folder answer.
const (
	FolderOutcomeOK      = "ok"
	FolderOutcomeRefused = "refused"
)

// Reasons the computer gives to a folder request beyond the folder reasons of the work core (not_absolute, protected, ...).
const (
	// FolderReasonWorkRegistered: the folder of a registered work changes with its registration, which this exchange does not do.
	FolderReasonWorkRegistered = "work_registered"
	// FolderReasonDialogCancelled: the owner closed the system dialog without choosing.
	FolderReasonDialogCancelled = "dialog_cancelled"
	// FolderReasonDialogUnavailable: the computer has no desktop session or no dialog to open.
	FolderReasonDialogUnavailable = "dialog_unavailable"
	// FolderReasonDialogBusy: another system dialog is open on the computer.
	FolderReasonDialogBusy = "dialog_busy"
	// FolderReasonInvalid: the request does not fit its kind.
	FolderReasonInvalid = "invalid"
	// FolderReasonBoxNotRepository: a box was asked for, but the folder is not a git repository or has no commit yet.
	FolderReasonBoxNotRepository = "box_not_repository"
	// FolderReasonBoxFailed: a box was asked for and git refused to make it; the work is bound to nothing.
	FolderReasonBoxFailed = "box_failed"
	// FolderReasonNameInvalid: the name of the folder holds a character that cannot be shown (a control character) or is too long for
	// the display name Core keeps; nothing was bound.
	FolderReasonNameInvalid = "name_invalid"
	// FolderReasonNoteBranchMissing: a box was asked for from the branch of a note, and the branch is not in the repository (it does not exist, is
	// no valid branch, or the commit of the note is not behind its tip). Nothing was made; the owner starts from the current branch or cancels
	// (IMPL-071 step Z7): the computer never starts from HEAD in silence.
	FolderReasonNoteBranchMissing = "note_branch_missing"
	// FolderReasonNoteUnavailable: the note the owner named cannot be read in the folder (it is gone, too large, or fails the checks of reading).
	FolderReasonNoteUnavailable = "note_unavailable"
	// FolderReasonFailed: the computer could not serve the request for a reason that is not the owner's to fix.
	FolderReasonFailed = "failed"
)

// FolderRequest is one question of the owner's site to the computer of a work. Which fields a kind uses is in the
// constants of the kinds; the other fields are empty. Mode is read or write and may be empty for choose and dialog, which
// then take write. Box asks, with the kind choose only, for a work in a box: a git worktree of the chosen repository on its own
// branch instead of the folder itself (IMPL-071 step P4).
type FolderRequest struct {
	ID     string `json:"id"`
	WorkID string `json:"workId"`
	Kind   string `json:"kind"`
	Input  string `json:"input,omitempty"`
	Parent string `json:"parent,omitempty"`
	Name   string `json:"name,omitempty"`
	Path   string `json:"path,omitempty"`
	Mode   string `json:"mode,omitempty"`
	Box    bool   `json:"box,omitempty"`
	// WantStack asks for the stack from a computer that announced CapabilityWorkFolderStackV1.
	WantStack bool `json:"wantStack,omitempty"`
	// ContinueFrom is, with the kind choose and Box, the id of the work whose note the box starts from: the worktree is made on a new branch at
	// the commit the note names for its branch, and the request is refused as note_branch_missing when the note names none that git confirms.
	// It is sent only to a computer that announced CapabilityWorkNoteV1 (IMPL-071 step Z7).
	ContinueFrom string `json:"continueFrom,omitempty"`
	// StartFromCurrent is, with ContinueFrom, the owner's explicit word to start the box from the current branch of the repository when the branch
	// of the note is missing: the note is still continued, only the starting point is the HEAD. It has no meaning without ContinueFrom.
	StartFromCurrent bool `json:"startFromCurrent,omitempty"`
	// Trial limits the run history of a project to the named trial work in its own copy.
	Trial bool `json:"trial,omitempty"`
}

// MaxFolderNotes bounds the notes of earlier works a listing offers for its directory.
const MaxFolderNotes = 5

// MaxFolderNoteTitleBytes bounds the title of a note in a listing; the computer cuts a longer one at a character boundary.
const MaxFolderNoteTitleBytes = 160

// MaxFolderNoteBranchBytes bounds the short name of the branch of a note.
const MaxFolderNoteBranchBytes = 200

// FolderNote is one note of an earlier work found in the directory a listing describes (IMPL-071 step Z7), as the computer read it with the
// checks of reading untrusted data. WorkID is the id of the earlier work, Title its title, UpdatedAt the time the note was written (RFC 3339
// UTC) and Tasks the number of tasks it lists. Branch is the short name of the branch it names (without refs/heads/), empty when it names none;
// BranchOK tells that git confirmed the branch (it exists and the commit of the note is behind its tip), so a box can start from it. Running tells
// that the earlier work is known to this computer and has not finished: by default it is not offered as the one to continue. ContinuedBy is the id
// of a work that already continued this note, from the hint file of the folder, empty when none; it is a hint, never the truth.
type FolderNote struct {
	WorkID      string `json:"workId"`
	Title       string `json:"title"`
	UpdatedAt   string `json:"updatedAt"`
	Tasks       int    `json:"tasks"`
	Branch      string `json:"branch,omitempty"`
	BranchOK    bool   `json:"branchOk,omitempty"`
	Running     bool   `json:"running,omitempty"`
	ContinuedBy string `json:"continuedBy,omitempty"`
}

// FolderNoteStatus is how the writing of the note of a work stands on the computer (IMPL-071 step Z7): WrittenAt is when the last note was written
// (RFC 3339 UTC, empty when none was), Error the word of the last failure (a word of the platform, never a path) and ErrorAt its time. A failure that
// a later writing cleared is not reported.
type FolderNoteStatus struct {
	WrittenAt string `json:"writtenAt,omitempty"`
	Error     string `json:"error,omitempty"`
	ErrorAt   string `json:"errorAt,omitempty"`
}

// ValidNoteWorkID reports whether id is the id of a work a note can be named by: a UUID in its lower-case hyphenated form, the form of the
// file name of a note (work.ValidNoteID, which a test keeps equal).
func ValidNoteWorkID(id string) bool {
	if len(id) != 36 {
		return false
	}
	for i := 0; i < len(id); i++ {
		c := id[i]
		switch {
		case i == 8 || i == 13 || i == 18 || i == 23:
			if c != '-' {
				return false
			}
		case (c < '0' || c > '9') && (c < 'a' || c > 'f'):
			return false
		}
	}
	return true
}

// ValidFolderNote checks one note of a listing: the id is a note id, the texts are display texts within their bounds, the time reads as RFC 3339
// and the task count is not negative.
func ValidFolderNote(n FolderNote) bool {
	if !ValidNoteWorkID(n.WorkID) || n.Tasks < 0 || !folderDisplayText(n.Title, MaxFolderNoteTitleBytes) || !folderDisplayText(n.Branch, MaxFolderNoteBranchBytes) {
		return false
	}
	if n.BranchOK && n.Branch == "" || n.ContinuedBy != "" && !ValidNoteWorkID(n.ContinuedBy) {
		return false
	}
	_, err := time.Parse(time.RFC3339, n.UpdatedAt)
	return err == nil
}

// MaxStackNames bounds the number of technology names one folder reports.
const MaxStackNames = 10

// MaxStackRuns bounds the number of runners one folder reports.
const MaxStackRuns = 10

// MaxStackMissing bounds the number of missing programs one folder reports.
const MaxStackMissing = 6

// FolderStack describes a project in closed-list words for technologies, supported runners and what the computer lacks.
type FolderStack struct {
	Names []string `json:"names"`
	Runs  []string `json:"runs"`
	// Missing names the programs the project needs and the computer does not have, bubblewrap among them, or guard when the
	// computer cannot keep the code of the project away from the files of the owner. A program that does not report it sends none.
	Missing []string `json:"missing,omitempty"`
}

// NormalizeFolderStack drops unrecognized and duplicate words and bounds the lists. Nil denotes an unknown stack.
func NormalizeFolderStack(stack *FolderStack) *FolderStack {
	if stack == nil {
		return nil
	}
	return &FolderStack{
		Names:   stackWords(stack.Names, []string{"node", "go", "python", "django", "php", "laravel", "ruby", "rails", "rust", "java", "kotlin", "dotnet", "swift", "make", "just", "task", "static"}, MaxStackNames),
		Runs:    stackWords(stack.Runs, []string{"npm", "pnpm", "yarn", "go", "python", "php", "make", "just", "task", "scripts", "bun", "cargo", "gradle", "maven", "dotnet", "ruby"}, MaxStackRuns),
		Missing: stackWords(stack.Missing, []string{"node", "pnpm", "yarn", "go", "uv", "python", "poetry", "php", "composer", "make", "just", "task", "bubblewrap", "guard", "bun", "cargo", "java", "gradle", "maven", "dotnet", "ruby"}, MaxStackMissing),
	}
}

func stackWords(words, allowed []string, limit int) []string {
	out := make([]string, 0, min(len(words), limit))
	for _, word := range words {
		if slices.Contains(allowed, word) && !slices.Contains(out, word) {
			out = append(out, word)
			if len(out) == limit {
				break
			}
		}
	}
	return out
}

// Description gives the team and its assistant the same bounded description of which parts can run and what the computer lacks.
func (s *FolderStack) Description() string {
	stack := NormalizeFolderStack(s)
	if stack == nil {
		return ""
	}
	names := stack.Names
	if len(names) == 0 {
		names = stack.Runs
	}
	var text string
	switch {
	case len(names) == 0:
		text = "Project stack unrecognized. Read and edit files, and report which checks could be run."
	case len(stack.Runs) == 0:
		text = "Project stack: " + strings.Join(names, ", ") + ". This computer cannot run its checks or site through the built-in project tools. Skip project_run and project_look for these parts, verify by reading, and tell the owner what was left unrun."
	default:
		text = "Project stack: " + strings.Join(names, ", ") + ". Built-in project tools can run only the parts that use " + strings.Join(stack.Runs, ", ") + ". Verify the remaining parts by reading and tell the owner what was left unrun."
	}
	if len(stack.Missing) > 0 {
		missing := slices.Clone(stack.Missing)
		if i := slices.Index(missing, "guard"); i >= 0 {
			missing[i] = "a working guard that keeps the project's code away from the owner's files"
		}
		text += " Missing on this computer: " + strings.Join(missing, ", ") + ". Do not try to run what needs it, and tell the owner that it is missing."
	}
	return text
}

// FolderEntry is one directory of a listing: Reason is empty when it may be the folder of the work and a reason of the work
// core otherwise; Repo tells that it holds a git repository and Docs names the instruction files found at its root.
type FolderEntry struct {
	// Stack describes the current folder when the request asked for it.
	Stack  *FolderStack `json:"stack,omitempty"`
	Name   string       `json:"name"`
	Reason string       `json:"reason,omitempty"`
	Repo   bool         `json:"repo,omitempty"`
	Docs   []string     `json:"docs,omitempty"`
}

// FolderListing is the listing of a directory: Dir is the directory whose children are listed (its path, shown to the
// owner and stored nowhere), Current describes Dir itself, Prefix is the start of a name the typed path ended with, and
// Entries are the child directories, at most MaxFolderEntries; More tells that others matched.
type FolderListing struct {
	// StackKnown records in Core that the request asked a capable program for the stack.
	StackKnown bool          `json:"-"`
	Dir        string        `json:"dir"`
	Current    FolderEntry   `json:"current"`
	Prefix     string        `json:"prefix,omitempty"`
	Entries    []FolderEntry `json:"entries"`
	More       bool          `json:"more,omitempty"`
	// Notes are the notes of earlier works in Dir itself, newest first, at most MaxFolderNotes (IMPL-071 step Z7). A computer without
	// CapabilityWorkNoteV1 sends none, and a listing without any is the listing of a folder with no note.
	Notes []FolderNote `json:"notes,omitempty"`
}

// FolderBox describes the box a work was bound to: Branch is the branch it works on, a value to show. The path of the box
// stays on the computer like every folder path (D-113, D-127 item 4).
type FolderBox struct {
	Branch string `json:"branch"`
}

// FolderChoice is the folder a computer set for a work, described without its path: the display name Core keeps and the
// mode. With Box the work is bound to a worktree of the folder, and Name is still the name of the folder the owner chose.
type FolderChoice struct {
	// RepositoryKey identifies the original repository directory on this computer without sending its path.
	RepositoryKey string `json:"repositoryKey,omitempty"`
	// Stack describes the chosen folder when the request asked for it.
	Stack *FolderStack `json:"stack,omitempty"`
	Name  string       `json:"name"`
	Mode  string       `json:"mode"`
	Repo  bool         `json:"repo,omitempty"`
	Docs  []string     `json:"docs,omitempty"`
	Box   *FolderBox   `json:"box,omitempty"`
}

// FolderAnswer is the computer's answer to the request ID of the work WorkID: ok with a Listing (list, create), a Folder
// (choose, dialog) or a ToolList (tools), or refused with a Reason word.
type FolderAnswer struct {
	ID      string          `json:"id"`
	WorkID  string          `json:"workId"`
	Outcome string          `json:"outcome"`
	Reason  string          `json:"reason,omitempty"`
	Listing *FolderListing  `json:"listing,omitempty"`
	Folder  *FolderChoice   `json:"folder,omitempty"`
	Tools   *FolderToolList `json:"tools,omitempty"`
	// Note is the answer to a note request: how the writing of the note of the work stands.
	Note *FolderNoteStatus `json:"note,omitempty"`
	Box  *FolderBoxPreview `json:"box,omitempty"`
	// Result and Shot answer the questions about the result of the work.
	Result *ResultChanges `json:"result,omitempty"`
	Shot   *ResultShot    `json:"shot,omitempty"`
	// Project carries the facts of a project without its local path.
	Project *ProjectBrief `json:"project,omitempty"`
}

// States of the terminal of a work as the preview of a box shows them (IMPL-071, D-143): none is no reserve, starting a shell that is
// being started, open a shell that lives, unknown a start whose outcome nobody knows (the owner may lift that block).
const (
	BoxTerminalNone     = "none"
	BoxTerminalStarting = "starting"
	BoxTerminalOpen     = "open"
	BoxTerminalUnknown  = "unknown"
)

// FolderBoxEntry is one top-level entry of the copy of a work that git does not track or ignores: its name inside the copy (never a path),
// the bytes it holds, whether it is a directory and whether git ignores it (otherwise it is untracked).
type FolderBoxEntry struct {
	Name    string `json:"name"`
	Bytes   int64  `json:"bytes"`
	Dir     bool   `json:"dir,omitempty"`
	Ignored bool   `json:"ignored,omitempty"`
}

// FolderBoxPreview is the answer to a box request: up to MaxFolderBoxEntries entries, largest first, how many there are in all, and the
// state of the terminal of the work (BoxTerminal* words).
type FolderBoxPreview struct {
	Entries  []FolderBoxEntry `json:"entries"`
	Total    int              `json:"total"`
	Terminal string           `json:"terminal"`
}

// FolderToolState is a tool of a role of the work as this computer holds it, described without its command: the role key, the
// tool name, whether it changes state, what the owner decided (ToolState* words) and the first characters of the fingerprint the
// owner names to allow it in the terminal. The text of the command, a path and any output never travel in this answer: Core knows
// the command from the revision of the role.
type FolderToolState struct {
	Role         string `json:"role"`
	Name         string `json:"name"`
	ChangesState bool   `json:"changesState,omitempty"`
	State        string `json:"state"`
	Digest       string `json:"digest"`
}

// FolderToolList is the answer to a tools request: the tools of the roles of the work on this computer. An empty list is an answer.
type FolderToolList struct {
	Tools []FolderToolState `json:"tools"`
}

// States of a tool in a FolderToolState: the decision of the owner on this computer. A tool with no decision is allowed (D-137).
const (
	ToolStateAllowed = "allowed"
	// ToolStatePending is no longer sent by this computer (D-137); the word stays valid so an older answer still reads.
	ToolStatePending = "pending"
	ToolStateRefused = "refused"
)

// FolderPollBody asks for the pending folder requests of the signing host, at most Limit (up to MaxFolderRequestsPerPoll).
type FolderPollBody struct {
	Limit int `json:"limit"`
}

// HostFolderPollRequest is the host request of HostFolderRequestsPathFormat.
type HostFolderPollRequest struct {
	wire.Header
	FolderPollBody
}

// FolderPollRequest is the forwarded request of FolderRequestsPath.
type FolderPollRequest struct {
	wire.Header
	Authority Authority      `json:"authority"`
	Body      FolderPollBody `json:"body"`
}

// FolderPollResponse lists the pending requests of the host, each handed out once, and Active, which tells the computer that
// an owner's site is waiting for answers now, so it polls faster.
type FolderPollResponse struct {
	wire.Header
	Requests []FolderRequest `json:"requests"`
	Active   bool            `json:"active"`
}

// HostFolderAnswerRequest is the host request of HostFolderAnswerPathFormat.
type HostFolderAnswerRequest struct {
	wire.Header
	FolderAnswer
}

// FolderAnswerRequest is the forwarded request of FolderAnswerPath.
type FolderAnswerRequest struct {
	wire.Header
	Authority Authority    `json:"authority"`
	Body      FolderAnswer `json:"body"`
}

// FolderAnswerResponse acknowledges an answer. It says nothing about whether a request still waited for it: an answer for an
// unknown or an expired request is dropped quietly.
type FolderAnswerResponse struct {
	wire.Header
}

// ValidFolderPoll reports whether the poll limit is between 1 and MaxFolderRequestsPerPoll.
func ValidFolderPoll(b FolderPollBody) bool {
	return b.Limit >= 1 && b.Limit <= MaxFolderRequestsPerPoll
}

// ValidFolderMode reports whether a mode of a request is empty, read or write.
func ValidFolderMode(mode string) bool {
	return mode == "" || mode == WorkspaceRead || mode == WorkspaceWrite
}

// folderText reports whether s is valid UTF-8 within limit bytes and holds no NUL.
func folderText(s string, limit int) bool {
	return len(s) <= limit && utf8.ValidString(s) && !strings.ContainsRune(s, 0)
}

// ValidFolderRequest checks the shape of one request: its ids are within MaxIDBytes, the kind is supported, only the
// fields of the kind are set and each is within its bound. Box is valid only with the kind choose.
func ValidFolderRequest(r FolderRequest) bool {
	if r.ID == "" || len(r.ID) > MaxIDBytes || r.WorkID == "" || len(r.WorkID) > MaxIDBytes || !ValidFolderMode(r.Mode) {
		return false
	}
	if !folderText(r.Input, MaxFolderPathBytes) || !folderText(r.Parent, MaxFolderPathBytes) || !folderText(r.Path, MaxFolderPathBytes) ||
		!folderText(r.Name, MaxFolderNameBytes) {
		return false
	}
	if r.Box && r.Kind != FolderKindChoose || r.Trial && r.Kind != FolderKindProject {
		return false
	}
	// A note to continue starts a box from its branch: it belongs to a choose of a box and to nothing else, and the word to start from the
	// current branch belongs to a note.
	if r.ContinueFrom != "" && (r.Kind != FolderKindChoose || !r.Box || !ValidNoteWorkID(r.ContinueFrom)) || r.StartFromCurrent && r.ContinueFrom == "" {
		return false
	}
	switch r.Kind {
	case FolderKindList:
		return r.Parent == "" && r.Name == "" && r.Path == "" && r.Mode == ""
	case FolderKindCreate:
		return r.Parent != "" && r.Name != "" && r.Input == "" && r.Path == "" && r.Mode == ""
	case FolderKindChoose:
		return r.Path != "" && r.Input == "" && r.Parent == "" && r.Name == ""
	case FolderKindDialog:
		return r.Input == "" && r.Parent == "" && r.Name == "" && r.Path == ""
	case FolderKindResult:
		return r.Input == "" && r.Parent == "" && r.Name == "" && r.Mode == ""
	case FolderKindProject:
		return r.Input == "" && r.Parent == "" && r.Name == "" && r.Mode == "" && !r.WantStack && (!r.Trial || r.Path == "")
	case FolderKindTools, FolderKindNote, FolderKindBox, FolderKindResultShot:
		return r.Input == "" && r.Parent == "" && r.Name == "" && r.Path == "" && r.Mode == ""
	}
	return false
}

// ValidFolderReason reports whether a reason is a fixed word: 1 to MaxFolderReasonBytes of lower-case letters, digits and
// underscores. A reason carries no path, and the alphabet is what keeps one from being put into it.
func ValidFolderReason(reason string) bool {
	if reason == "" || len(reason) > MaxFolderReasonBytes {
		return false
	}
	for _, c := range reason {
		if (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != '_' {
			return false
		}
	}
	return true
}

// validFolderEntry checks one entry of a listing.
func validFolderEntry(e FolderEntry) bool {
	if e.Name == "" || !folderText(e.Name, MaxFolderNameBytes) || len(e.Docs) > MaxFolderDocs {
		return false
	}
	if e.Reason != "" && !ValidFolderReason(e.Reason) {
		return false
	}
	for _, d := range e.Docs {
		if d == "" || !folderText(d, MaxFolderNameBytes) {
			return false
		}
	}
	return true
}

// ValidFolderListing checks a listing: a directory path and an entry list within their bounds.
func ValidFolderListing(l FolderListing) bool {
	if l.Dir == "" || !folderText(l.Dir, MaxFolderPathBytes) || !folderText(l.Prefix, MaxFolderNameBytes) ||
		len(l.Entries) > MaxFolderEntries || !validFolderEntry(l.Current) {
		return false
	}
	for _, e := range l.Entries {
		if !validFolderEntry(e) {
			return false
		}
	}
	if len(l.Notes) > MaxFolderNotes {
		return false
	}
	for _, n := range l.Notes {
		if !ValidFolderNote(n) {
			return false
		}
	}
	return true
}

// validFolderNoteStatus checks a note status: the times read as RFC 3339 and the failure is a fixed word.
func validFolderNoteStatus(s FolderNoteStatus) bool {
	for _, at := range []string{s.WrittenAt, s.ErrorAt} {
		if at == "" {
			continue
		}
		if _, err := time.Parse(time.RFC3339, at); err != nil {
			return false
		}
	}
	return s.Error == "" && s.ErrorAt == "" || ValidFolderReason(s.Error) && s.ErrorAt != ""
}

// Bounds of the branch of a box: BoxBranchPrefix, then one word of at most MaxBoxBranchWordBytes characters.
const (
	// BoxBranchPrefix starts the branch of every box.
	BoxBranchPrefix = "box/"
	// MaxBoxBranchWordBytes bounds the word after BoxBranchPrefix.
	MaxBoxBranchWordBytes = 64
)

// ValidBoxBranch reports whether a branch has the form of the branch of a box, ^box/[a-z0-9][a-z0-9._-]{0,63}$: so it can carry
// neither a path nor a control character, and it is a valid name of a git branch apart from the endings the computer never makes.
func ValidBoxBranch(branch string) bool {
	word, ok := strings.CutPrefix(branch, BoxBranchPrefix)
	if !ok || word == "" || len(word) > MaxBoxBranchWordBytes {
		return false
	}
	for i := 0; i < len(word); i++ {
		c := word[i]
		alnum := (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9')
		if !alnum && (i == 0 || (c != '.' && c != '_' && c != '-')) {
			return false
		}
	}
	return true
}

// folderDisplayText reports whether s is a text to show: valid UTF-8 within limit bytes, with no control character of any kind (the
// C0 characters, DEL and the C1 characters such as U+0085: unicode.IsControl).
func folderDisplayText(s string, limit int) bool {
	return folderText(s, limit) && !strings.ContainsFunc(s, unicode.IsControl)
}

// ValidFolderDisplayName reports whether a folder name may be the display name Core keeps: the rule ValidFolderChoice applies to
// FolderChoice.Name. The computer asks it before it binds a folder, so an answer the contract refuses is never made for a folder
// that is already bound.
func ValidFolderDisplayName(name string) bool {
	return name != "" && folderDisplayText(name, MaxFolderNameBytes) && !strings.ContainsAny(name, "/\\")
}

// ValidFolderChoice checks a chosen folder: a display name, never a path and without a control character, a mode that is read or
// write, and a box branch of the form ValidBoxBranch.
func ValidFolderChoice(c FolderChoice) bool {
	if c.RepositoryKey != "" && (c.Box == nil || !validRepositoryKey(c.RepositoryKey)) {
		return false
	}
	if c.Box != nil && !ValidBoxBranch(c.Box.Branch) {
		return false
	}
	if !ValidFolderDisplayName(c.Name) ||
		(c.Mode != WorkspaceRead && c.Mode != WorkspaceWrite) || len(c.Docs) > MaxFolderDocs {
		return false
	}
	for _, d := range c.Docs {
		if d == "" || !folderText(d, MaxFolderNameBytes) {
			return false
		}
	}
	return true
}

// validFolderBoxPreview checks a box preview: entries within MaxFolderBoxEntries with names that can be shown, sizes that are not negative,
// a total that is not less than the entries and a terminal word of the four.
func validFolderBoxPreview(p FolderBoxPreview) bool {
	if len(p.Entries) > MaxFolderBoxEntries || p.Total < len(p.Entries) {
		return false
	}
	switch p.Terminal {
	case BoxTerminalNone, BoxTerminalStarting, BoxTerminalOpen, BoxTerminalUnknown:
	default:
		return false
	}
	for _, e := range p.Entries {
		if e.Name == "" || e.Bytes < 0 || !folderDisplayText(e.Name, MaxFolderNameBytes) || strings.ContainsAny(e.Name, "/\\") {
			return false
		}
	}
	return true
}

// validFolderToolList checks a tools answer: within MaxFolderTools, each tool with a role key and a name within their bounds, a
// state word and a hexadecimal fingerprint prefix.
func validFolderToolList(l FolderToolList) bool {
	if len(l.Tools) > MaxFolderTools {
		return false
	}
	for _, t := range l.Tools {
		if t.Role == "" || !folderText(t.Role, MaxRoleKeyBytes) || t.Name == "" || !folderText(t.Name, MaxFolderNameBytes) {
			return false
		}
		if t.State != ToolStateAllowed && t.State != ToolStatePending && t.State != ToolStateRefused {
			return false
		}
		if t.Digest == "" || len(t.Digest) > FolderToolDigestChars {
			return false
		}
		for _, c := range t.Digest {
			if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
				return false
			}
		}
	}
	return true
}

// ValidFolderAnswer checks the identifiers, the single payload or refusal and the encoded size of the answer.
func ValidFolderAnswer(a FolderAnswer) bool {
	if a.ID == "" || len(a.ID) > MaxIDBytes || a.WorkID == "" || len(a.WorkID) > MaxIDBytes {
		return false
	}
	payloads := countSet(a.Listing != nil, a.Folder != nil, a.Tools != nil, a.Note != nil, a.Box != nil, a.Result != nil, a.Shot != nil, a.Project != nil)
	switch a.Outcome {
	case FolderOutcomeOK:
		if a.Reason != "" || payloads != 1 {
			return false
		}
		if a.Listing != nil && !ValidFolderListing(*a.Listing) {
			return false
		}
		if a.Folder != nil && !ValidFolderChoice(*a.Folder) {
			return false
		}
		if a.Tools != nil && !validFolderToolList(*a.Tools) {
			return false
		}
		if a.Note != nil && !validFolderNoteStatus(*a.Note) {
			return false
		}
		if a.Box != nil && !validFolderBoxPreview(*a.Box) {
			return false
		}
		if a.Result != nil && !a.Result.valid() || a.Shot != nil && !a.Shot.valid() || a.Project != nil && !a.Project.valid() {
			return false
		}
	case FolderOutcomeRefused:
		if !ValidFolderReason(a.Reason) || payloads != 0 {
			return false
		}
	default:
		return false
	}
	raw, err := json.Marshal(a)
	return err == nil && len(raw) <= MaxFolderAnswerBytes && (a.Project == nil || len(raw) <= MaxProjectBriefBytes)
}

// countSet counts the true values.
func countSet(set ...bool) int {
	n := 0
	for _, b := range set {
		if b {
			n++
		}
	}
	return n
}

// validRepositoryKey checks the opaque repository identity a computer may report with a box.
func validRepositoryKey(key string) bool {
	return len(key) == 32 && strings.IndexFunc(key, func(c rune) bool {
		return (c < '0' || c > '9') && (c < 'a' || c > 'f')
	}) < 0
}
