package orchestration

import (
	"errors"
	"slices"
	"strings"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/loopv1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workfilesv1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/worksessionv1"
)

// ErrGrantDenied refuses a Work grant that the owner's personal worker does not back: a grant on another origin, on
// another person's run, or for a capability the machine does not announce for its executor. It is a final refusal of
// the job (IMPL-067 B4 item 13).
var ErrGrantDenied = errors.New("work grant denied")

// CapabilityPersonalRoleToolsV1 marks a host that can serve and authorize the frozen personal role tools of a Messenger task.
const CapabilityPersonalRoleToolsV1 = "personal_role_tools_v1"

// CapabilityPersonalRoleImageOutputV1 marks a host that returns declared PNG role-tool output as typed personal-role MCP image content.
const CapabilityPersonalRoleImageOutputV1 = "personal_role_image_output_v1"

// CapabilityFileChanges marks a program that changes files in the owner's folders, keeps the previous versions and syncs the cards of
// the changes (D-240).
const CapabilityFileChanges = "file_changes_v1"

// CapabilityWorkEnableV1 marks a program that can turn Work on by an owner's command from the site and start itself again with it
// (IMPL-119, D-221 item 6). A program that predates it is never handed the command.
const CapabilityWorkEnableV1 = "work_enable_v1"

// CapabilityWorkEnablingV1 marks a program waiting for a safe restart after its owner enabled Work.
const CapabilityWorkEnablingV1 = "work_enabling_v1"

// What a personal computer can do for a Work now, judged once by the Orchestrator ([JudgeWork]). An empty word is not known: the
// computer registered no executor yet.
const (
	// WorkLive: the local work core of the computer runs.
	WorkLive = "live"
	// WorkCoreDown: the owner turned Work on and its core does not run.
	WorkCoreDown = "core_off"
	// WorkEnabling: the program recorded the choice from the site and waits for a safe moment to start itself again.
	WorkEnabling = "enabling"
	// WorkOff: the program knows Work and its owner has not turned it on.
	WorkOff = "off"
	// WorkOutdated: the program is below the release the server admits, or predates Work.
	WorkOutdated = "outdated"
	// WorkUpdating: the program is below that release and its work core runs: it knows Work and updates itself.
	WorkUpdating = "updating"
	// WorkNoProvider: the computer is connected with its program alone (D-173). It is judged by the machine's scope, not by [JudgeWork].
	WorkNoProvider = "no_provider"
)

// WorkReport is what a personal computer can do for a Work now. State is one of the words above; CanEnable says that the program takes
// the owner's command to turn Work on; HostGeneration is the registration generation the report was made with.
type WorkReport struct {
	State          string
	CanEnable      bool
	HostGeneration int64
}

// JudgeWork judges what a computer can do for a Work by the features its program announced, one list per executor. The program announces
// its marks with every executor, so one row is enough for each of them. A program that announces neither mark of the work core has the
// choice off only when it is proven to know the marks: it announces its own ability to turn Work on, or
// work_session_start_context_v1, which every program announces unconditionally with every executor since 18 November 2026, after the mark
// work_core_enabled_v1 of 5 November. Without that proof the program is too old, not switched off. updateRequired says that the release is
// below the floor: such a program is never handed the command, and one whose core runs is not too old for Work — it is updating.
func JudgeWork(updateRequired bool, announced [][]string) (state string, canEnable bool) {
	has := func(feature string) bool {
		return slices.ContainsFunc(announced, func(row []string) bool { return slices.Contains(row, feature) })
	}
	switch {
	case updateRequired && has(workbridgev1.CapabilityWorkCore):
		return WorkUpdating, false
	case updateRequired:
		return WorkOutdated, false
	case len(announced) == 0:
		return "", false
	}
	canEnable = has(CapabilityWorkEnableV1)
	switch {
	case has(workbridgev1.CapabilityWorkCore):
		return WorkLive, canEnable
	case has(workbridgev1.CapabilityWorkCoreEnabled):
		return WorkCoreDown, canEnable
	case has(CapabilityWorkEnablingV1):
		return WorkEnabling, canEnable
	case canEnable, has(worksessionv1.CapabilityStartContextV1):
		return WorkOff, canEnable
	}
	return WorkOutdated, false
}

// matrixRow reports whether a feature is one of the rows of the CLI adapters that begin with "mcp:" and are not
// capabilities: they say how a CLI treats MCP servers, not which server tool a machine offers. Only these exact rows are
// skipped; every other name that begins with "mcp:" is judged by the grammar, so a truncated or forged one ("mcp:devops",
// "mcp:") makes the whole set malformed and announces nothing (fail closed).
func matrixRow(name string) bool { return name == "mcp:per-job" || name == "mcp:none" }

// capabilityNamespace reports whether a feature belongs to the capability names of [workbridgev1]: the work folder names
// and mcp:<server>:<tool>. Other executor features are not capabilities, among them cross_person_safe_v1 and the matrix
// rows of the CLI adapters ([matrixRow]). A capability set is judged as a whole, so counting a matrix row would make the
// whole set malformed and announce nothing, which a live run of IMPL-067 B4 found.
func capabilityNamespace(name string) bool {
	return strings.HasPrefix(name, "workspace.") || (strings.HasPrefix(name, "mcp:") && !matrixRow(name))
}

// ValidCapabilityName reports whether name follows the grammar of [workbridgev1]: workspace.read, workspace.write, or
// mcp:<server>:<tool>, whose server and tool are non-empty and made of lower-case letters, digits, '.', '_' and '-'.
// A name is at most workbridgev1.MaxCapabilityBytes long.
func ValidCapabilityName(name string) bool {
	if name == "" || len(name) > workbridgev1.MaxCapabilityBytes {
		return false
	}
	switch name {
	case workbridgev1.CapabilityWorkspaceRead, workbridgev1.CapabilityWorkspaceWrite:
		return true
	}
	parts := strings.Split(name, ":")
	return len(parts) == 3 && parts[0] == "mcp" && validCapabilitySegment(parts[1]) && validCapabilitySegment(parts[2])
}

// validCapabilitySegment reports whether one segment of an mcp capability is non-empty and uses the allowed alphabet.
func validCapabilitySegment(s string) bool {
	if s == "" {
		return false
	}
	for _, c := range s {
		if (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != '.' && c != '_' && c != '-' {
			return false
		}
	}
	return true
}

// ValidCapabilities reports whether names is a bounded set of valid capabilities without repetition: at most
// workbridgev1.MaxCapabilities names, each accepted by [ValidCapabilityName].
func ValidCapabilities(names []string) bool {
	if len(names) > workbridgev1.MaxCapabilities {
		return false
	}
	for i, n := range names {
		if !ValidCapabilityName(n) || slices.Contains(names[:i], n) {
			return false
		}
	}
	return true
}

// MaxAnnouncedCapabilities bounds the public Work capability lists: the grantable capabilities and the Work protocol markers.
// Internal delivery, resume, owner skill and folder negotiation markers are filtered from those lists.
const MaxAnnouncedCapabilities = workbridgev1.MaxCapabilities + len([...]string{
	workbridgev1.CapabilityWorkAuthorV1, workbridgev1.CapabilityWorkCoop, workbridgev1.CapabilityWorkCore, workbridgev1.CapabilityWorkCoreEnabled,
	workbridgev1.CapabilityWorkFolderUIV1, workbridgev1.CapabilityWorkFolderDialogV1, workbridgev1.CapabilityWorkRoleToolsV1, workbridgev1.CapabilityWorkRoleImageOutputV1,
	workbridgev1.CapabilityWorkImageGenerationV1, workbridgev1.CapabilityWorkRoleToolConsentV1,
	workbridgev1.CapabilityWorkStagesV2, workbridgev1.CapabilityWorkBoxV1, workfilesv1.CapabilityWorkFilesV1, workbridgev1.CapabilityWorkShellV1,
	workbridgev1.CapabilityWorkReplyV1, workbridgev1.CapabilityWorkNoteV1, workbridgev1.CapabilityWorkResourcesV1, workbridgev1.CapabilityWorkDecisionsV1,
	workbridgev1.CapabilityWorkProjectMemoryV1,
	workbridgev1.CapabilityWorkHandoffV1, workbridgev1.CapabilityWorkTaskSessionV1, workbridgev1.CapabilityWorkSessionSettingsV1,
	workbridgev1.CapabilityWorkStopV1, workbridgev1.CapabilityWorkDueDutyV1, workbridgev1.CapabilityWorkNativeDutyFenceV1, workbridgev1.CapabilityWorkResumeOnlyV1,
	workbridgev1.CapabilityWorkEngineerV1,
	workbridgev1.CapabilityWorkNativeCoordinationV1,
	CapabilityPersonalRoleToolsV1, CapabilityPersonalRoleImageOutputV1, CapabilityFileChanges, loopv1.CapabilityVariables,
})

// AnnouncedCapabilities returns the capabilities among an executor's announced features, in the order announced. A set
// that is malformed or beyond its bound announces nothing: the machine's capabilities are then unknown, so nothing is
// granted (fail closed).
func AnnouncedCapabilities(features []string) []string {
	var folderStack, resumeAcrossModels, workRetry, projectFolder, workResult, dueDuty, nativeDutyFence, nativeCoordination, sourceSheet, imageGeneration bool
	var caps []string
	var roleToolConsent, variables bool
	author, coop, core, enabled, folderUI, folderDialog, roleTools, roleImageOutput, stagesV2, box, files, shell, reply, note, resources, decisions := false, false, false, false, false, false, false, false, false, false, false, false, false, false, false, false
	handoff, taskSession, sessionSettings, stopWork, resumeOnly, personalRoleTools, personalRoleImageOutput := false, false, false, false, false, false, false
	var engineer bool
	var projectMemory, projectBrief bool
	var ownerSkills bool
	var fileChanges, computerAnswer bool
	for _, f := range features {
		switch {
		case f == workbridgev1.CapabilityWorkAuthorV1:
			// A protocol marker of the host, not a grantable capability (D-114): it passes through here but is not a
			// valid capability name, so a grant or a role cannot name it.
			author = true
		case f == workbridgev1.CapabilityWorkCoop:
			// The marker of the cooperation protocol (IMPL-067 10B, K106, K117), passed like work_author_v1 and for the
			// same reason: it is no capability a role or a grant can name. The host announces it only when its configuration turns the
			// cooperation on (IMPL-067 10F).
			coop = true
		case f == workbridgev1.CapabilityWorkCore:
			// The local work core runs on the machine (IMPL-067 B5c-2): a marker of the host like the two above, no capability
			// a role or a grant can name. The host announces it only while its supervised core is verified and answers.
			core = true
		case f == workbridgev1.CapabilityWorkCoreEnabled:
			// The owner turned Work on for the machine, whether or not the core runs; read together with the marker above.
			enabled = true
		case f == workbridgev1.CapabilityWorkFolderUIV1:
			// The computer serves the folder requests of the owner's site (IMPL-070, D-127): a marker of the host like the ones
			// above, no capability a role or a grant can name. The host announces it only while its work core is live.
			folderUI = true
		case f == workbridgev1.CapabilityWorkFolderDialogV1:
			// The computer can also open the system folder dialog of its desktop; announced beside the marker above.
			folderDialog = true
		case f == workbridgev1.CapabilityWorkFolderStackV1:
			folderStack = true
		case f == workbridgev1.CapabilityWorkProjectBriefV1:
			projectBrief = true
		case f == workbridgev1.CapabilityWorkRoleToolsV1:
			// The computer can store the tools of the roles, ask its owner to allow one and run an allowed one (IMPL-070 B5a,
			// D-129): a marker of the host, no capability a role or a grant can name.
			roleTools = true
		case f == loopv1.CapabilityVariables:
			variables = true
		case f == workbridgev1.CapabilityWorkRoleToolConsentV1:
			roleToolConsent = true
		case f == workbridgev1.CapabilityWorkRoleImageOutputV1:
			// The selected executor and the live local Work core can return a role-tool image as typed MCP content.
			roleImageOutput = true
		case f == workbridgev1.CapabilityWorkImageGenerationV1:
			imageGeneration = true
		case f == workbridgev1.CapabilityWorkStagesV2:
			// The computer knows the stages of the pool and the take-over of a task (IMPL-071, D-138): a marker of the host, no capability
			// a role or a grant can name.
			stagesV2 = true
		case f == workbridgev1.CapabilityWorkBoxV1:
			// The computer can make a box for a work, a git worktree of the folder the owner chose on a branch of its own (IMPL-071
			// step P4): a marker of the host, no capability a role or a grant can name.
			box = true
		case f == workfilesv1.CapabilityWorkFilesV1:
			// The computer keeps the files of a Work in its own store and moves them over the stream routes (IMPL-071 P7): a
			// marker of the host, no capability a role or a grant can name. Core reads it from stage 4 on.
			files = true
		case f == workbridgev1.CapabilityWorkShellV1:
			// The read-only terminal of a work passed its probe on the binary this executor runs (IMPL-071 Z5): a marker of the
			// host, no capability a role or a grant can name.
			shell = true
		case f == workbridgev1.CapabilityWorkReplyV1:
			// The computer shows the reply block of a message to the agent (IMPL-071 P8, D-145): a marker of the host, no capability a
			// role or a grant can name.
			reply = true
		case f == workbridgev1.CapabilityWorkNoteV1:
			// The work core keeps the note of every work in its folder and can continue a note (IMPL-071 Z7): a marker of the host, no
			// capability a role or a grant can name.
			note = true
		case f == workbridgev1.CapabilityWorkProjectMemoryV1:
			projectMemory = true
		case f == workbridgev1.CapabilityWorkResourcesV1:
			// The work core keeps the copy of a project as a resource of the work (IMPL-071, D-143): a marker of the host, no capability a role
			// or a grant can name.
			resources = true
		case f == workbridgev1.CapabilityWorkDecisionsV1:
			// The work core keeps the journal of the decisions of a work (IMPL-071, D-147): a marker of the host, no capability a role or a grant can
			// name.
			decisions = true
		case f == workbridgev1.CapabilityWorkEngineerV1:
			engineer = true
		case f == workbridgev1.CapabilityWorkOwnerSkillsV1:
			// The computer lists and reads the owner's own CLI skills for a role of a personal Work (D-251).
			ownerSkills = true
		case f == workbridgev1.CapabilityWorkHandoffV1:
			// The work core keeps the handoff of a task (IMPL-072, D-148): a marker of the host, no capability a role or a grant can name.
			handoff = true
		case f == workbridgev1.CapabilityWorkTaskSessionV1:
			// The host keeps the native session of a task (IMPL-072 A1): a marker of the host, no capability a role or a grant can name.
			taskSession = true
		case f == workbridgev1.CapabilityWorkSessionSettingsV1:
			// The work core takes the memory of a task from Core (IMPL-072, D-148): a marker of the host, no capability a role or a grant can name.
			sessionSettings = true
		case f == workbridgev1.CapabilityWorkDueDutyV1:
			dueDuty = true
		case f == workbridgev1.CapabilityWorkNativeDutyFenceV1:
			nativeDutyFence = true
		case f == workbridgev1.CapabilityWorkNativeCoordinationV1:
			nativeCoordination = true
		case f == workbridgev1.CapabilityWorkSourceSheetV1:
			sourceSheet = true
		case f == workbridgev1.CapabilityWorkStopV1:
			// The work core stops a whole work on stop_work (IMPL-072, P9): a marker of the host, no capability a role or a grant can name.
			stopWork = true
		case f == workbridgev1.CapabilityWorkResultV1:
			// The work core judges, transfers and returns the result of a work (D-224): a marker of the host, no capability a role or a grant can name.
			workResult = true
		case f == workbridgev1.CapabilityWorkRetryV1:
			// The work core starts a failed task again on retry_item (IMPL-119): a marker of the host, read by the delivery of commands.
			workRetry = true
		case f == workbridgev1.CapabilityWorkComputerAnswerV1:
			// The work core gives its lead the answer of the computer's agent (D-241): a marker of the host, read by the delivery of commands.
			computerAnswer = true
		case f == workbridgev1.CapabilityWorkProjectFolderV1:
			// The work core prepares the project folder of a new work (IMPL-122, D-224): a marker of the host, read by the creation of works.
			projectFolder = true
		case f == workbridgev1.CapabilityResumeAcrossModelsV1:
			resumeAcrossModels = true
		case f == workbridgev1.CapabilityWorkResumeOnlyV1:
			// The host refuses a resume-only turn it cannot go on with before the CLI is called (D-149): a marker of the host, no capability a
			// role or a grant can name.
			resumeOnly = true
		case f == CapabilityPersonalRoleToolsV1:
			// The host can serve a Messenger task's frozen personal role tools and recheck its current binding per call.
			personalRoleTools = true
		case f == CapabilityPersonalRoleImageOutputV1:
			// The host can turn explicitly declared PNG role-tool output into typed personal-role MCP image content.
			personalRoleImageOutput = true
		case f == CapabilityFileChanges:
			// The computer can change files in the folders its owner allowed to change, and keeps what is needed to return them.
			fileChanges = true
		case capabilityNamespace(f):
			caps = append(caps, f)
		}
	}
	if !ValidCapabilities(caps) {
		return nil
	}
	if author {
		caps = append(caps, workbridgev1.CapabilityWorkAuthorV1)
	}
	if coop {
		caps = append(caps, workbridgev1.CapabilityWorkCoop)
	}
	if core {
		caps = append(caps, workbridgev1.CapabilityWorkCore)
	}
	if enabled {
		caps = append(caps, workbridgev1.CapabilityWorkCoreEnabled)
	}
	if folderUI {
		caps = append(caps, workbridgev1.CapabilityWorkFolderUIV1)
	}
	if folderDialog {
		caps = append(caps, workbridgev1.CapabilityWorkFolderDialogV1)
	}
	if folderStack {
		caps = append(caps, workbridgev1.CapabilityWorkFolderStackV1)
	}
	if projectBrief {
		caps = append(caps, workbridgev1.CapabilityWorkProjectBriefV1)
	}
	if roleTools {
		caps = append(caps, workbridgev1.CapabilityWorkRoleToolsV1)
	}
	if roleTools && roleToolConsent {
		caps = append(caps, workbridgev1.CapabilityWorkRoleToolConsentV1)
		// Registry support is a protocol marker for the isolated reader, never a grant.
		if variables {
			caps = append(caps, loopv1.CapabilityVariables)
		}
	}
	if roleImageOutput && roleTools {
		caps = append(caps, workbridgev1.CapabilityWorkRoleImageOutputV1)
	}
	if imageGeneration && core && roleTools && files {
		caps = append(caps, workbridgev1.CapabilityWorkImageGenerationV1)
	}
	if stagesV2 {
		caps = append(caps, workbridgev1.CapabilityWorkStagesV2)
	}
	if box {
		caps = append(caps, workbridgev1.CapabilityWorkBoxV1)
	}
	if resources {
		caps = append(caps, workbridgev1.CapabilityWorkResourcesV1)
	}
	if files {
		caps = append(caps, workfilesv1.CapabilityWorkFilesV1)
	}
	if shell {
		caps = append(caps, workbridgev1.CapabilityWorkShellV1)
	}
	if reply {
		caps = append(caps, workbridgev1.CapabilityWorkReplyV1)
	}
	if note {
		caps = append(caps, workbridgev1.CapabilityWorkNoteV1)
	}
	if projectMemory {
		caps = append(caps, workbridgev1.CapabilityWorkProjectMemoryV1)
	}
	if decisions {
		caps = append(caps, workbridgev1.CapabilityWorkDecisionsV1)
	}
	if engineer {
		caps = append(caps, workbridgev1.CapabilityWorkEngineerV1)
	}
	if handoff {
		caps = append(caps, workbridgev1.CapabilityWorkHandoffV1)
	}
	if taskSession {
		caps = append(caps, workbridgev1.CapabilityWorkTaskSessionV1)
	}
	if sessionSettings {
		caps = append(caps, workbridgev1.CapabilityWorkSessionSettingsV1)
	}
	if dueDuty {
		caps = append(caps, workbridgev1.CapabilityWorkDueDutyV1)
		if nativeDutyFence {
			caps = append(caps, workbridgev1.CapabilityWorkNativeDutyFenceV1)
		}
	}
	if core && nativeCoordination {
		caps = append(caps, workbridgev1.CapabilityWorkNativeCoordinationV1)
	}
	if core && sourceSheet {
		caps = append(caps, workbridgev1.CapabilityWorkSourceSheetV1)
	}
	if stopWork {
		caps = append(caps, workbridgev1.CapabilityWorkStopV1)
	}
	if core && workResult {
		caps = append(caps, workbridgev1.CapabilityWorkResultV1)
	}
	if core && workRetry {
		caps = append(caps, workbridgev1.CapabilityWorkRetryV1)
	}
	if core && computerAnswer {
		caps = append(caps, workbridgev1.CapabilityWorkComputerAnswerV1)
	}
	if core && projectFolder {
		caps = append(caps, workbridgev1.CapabilityWorkProjectFolderV1)
	}
	if core && roleTools && ownerSkills {
		caps = append(caps, workbridgev1.CapabilityWorkOwnerSkillsV1)
	}
	if resumeAcrossModels {
		caps = append(caps, workbridgev1.CapabilityResumeAcrossModelsV1)
	}
	if resumeOnly {
		caps = append(caps, workbridgev1.CapabilityWorkResumeOnlyV1)
	}
	if personalRoleTools {
		caps = append(caps, CapabilityPersonalRoleToolsV1)
	}
	if personalRoleImageOutput {
		caps = append(caps, CapabilityPersonalRoleImageOutputV1)
	}
	if fileChanges {
		caps = append(caps, CapabilityFileChanges)
	}
	return caps
}

// HasWorkGrant reports whether the authority carries a Work grant, a workspace mode or granted capabilities.
func (a ProviderAuthority) HasWorkGrant() bool {
	return a.WorkspaceMode != "" || len(a.GrantedCapabilities) > 0
}

// checkWorkGrant checks the shape of a Work grant. A grant exists only for a core_work run on the owner's own computer:
// another origin, a machine-less run and another person's run are refused with [ErrGrantDenied]. The granted names are
// valid and distinct, the workspace mode is closed, and its workspace capability is granted exactly when the mode needs
// one (read needs workspace.read, write needs workspace.write, none names no workspace capability). Malformed shapes are
// [ErrInvalid]. A run without a grant passes.
func (a ProviderAuthority) checkWorkGrant() error {
	if !a.HasWorkGrant() {
		return nil
	}
	if a.Origin != OriginCoreWork.Scope() || a.PersonalHostID == "" || a.CrossPerson() {
		return ErrGrantDenied
	}
	if !ValidCapabilities(a.GrantedCapabilities) {
		return ErrInvalid
	}
	var need string
	switch a.WorkspaceMode {
	case workbridgev1.WorkspaceNone:
	case workbridgev1.WorkspaceRead:
		need = workbridgev1.CapabilityWorkspaceRead
	case workbridgev1.WorkspaceWrite:
		need = workbridgev1.CapabilityWorkspaceWrite
	default:
		return ErrInvalid
	}
	for _, c := range a.GrantedCapabilities {
		if (c == workbridgev1.CapabilityWorkspaceRead || c == workbridgev1.CapabilityWorkspaceWrite) && c != need {
			return ErrInvalid
		}
	}
	if need != "" && !slices.Contains(a.GrantedCapabilities, need) {
		return ErrInvalid
	}
	return nil
}

// WithinWorkGrant reports whether every capability the authority grants is among announced, the capabilities the
// personal worker's host announces for its executor at intake (IMPL-067 B4 item 13). A missing one is [ErrGrantDenied];
// an authority without a grant is always within it.
func (a ProviderAuthority) WithinWorkGrant(announced []string) error {
	for _, c := range a.GrantedCapabilities {
		if !slices.Contains(announced, c) {
			return ErrGrantDenied
		}
	}
	return nil
}
