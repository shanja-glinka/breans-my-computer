package workstate

import (
	"strings"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// The outcomes of a recorded call of a tool that tell whether it acted (D-245). They are words of this program.
const (
	// ToolStarted is written before the program starts; a row that keeps it belongs to a call nobody saw the end of.
	ToolStarted = "started"
	// ToolSucceeded is the end of a program that did what it was asked.
	ToolSucceeded = "ok"
	// ToolExitFailed is the end of a tool that returned a nonzero exit code.
	ToolExitFailed = "exit_failed"
	// ToolNotStarted, ToolNotPermitted and ToolBadArguments end a call whose program never ran.
	ToolNotStarted   = "not_started"
	ToolNotPermitted = "refused"
	ToolBadArguments = "bad_arguments"
	// TelegramAuthorized is the grant of a write to Telegram, the other outcomes of a write begin with the words below.
	TelegramAuthorized = "telegram_authorized"
	telegramConfirmed  = "telegram_confirmed"
	telegramFailed     = "telegram_failed"
	telegramNotSent    = "telegram_not_sent"
	telegramWord       = "telegram_"
)

// WorkFolder is the folder of a Work as the store of this computer holds it; the zero value is a Work without one.
type WorkFolder struct{ Path, Mode string }

// GrantedWorkspace is the mode of the work folder Core granted the participant of the attempt for its role, "" when none is known.
func GrantedWorkspace(st work.State, att work.Attempt) string {
	for _, p := range st.Work.Participants {
		if p.ID != att.ParticipantID {
			continue
		}
		for _, g := range p.RoleGrants {
			if g.Key == att.Snapshot.Role {
				return g.Workspace
			}
		}
	}
	return ""
}

// AttemptEvidence says what the computer knows of an attempt that was cut off (D-245): where its run could write, from the grant and the record of the
// copy, and which external actions it began, from the calls of its tools. ended is the proof that the run is over. The words of the model are no part
// of it. An attempt the state does not hold has written anywhere.
func AttemptEvidence(st work.State, executionID string, folder WorkFolder, calls []ToolCall, tools []StoredTool, ended bool) *work.Evidence {
	facts := &work.Evidence{RunEnded: ended}
	for _, att := range st.Attempts {
		if att.ExecutionRequestID != executionID {
			continue
		}
		facts.NoWrite = !mayWrite(st, att, folder)
		r := st.Resource
		facts.CopyPreserved = r != nil && r.AdmitsFolder() && r.Facts.Path != "" && r.Facts.Path == folder.Path
		facts.Contained = facts.NoWrite || facts.CopyPreserved
		break
	}
	facts.CompletedActions, facts.UnfinishedAction = externalActions(executionID, calls, tools)
	return facts
}

// mayWrite reports a run that could change the work folder. The host opens the folder with the granted mode, and a service participant only reads.
func mayWrite(st work.State, att work.Attempt, folder WorkFolder) bool {
	if folder.Path == "" || folder.Mode != workbridgev1.WorkspaceWrite {
		return false
	}
	for _, p := range st.Work.Participants {
		if p.ID == att.ParticipantID && p.Kind.Service() {
			return false
		}
	}
	grant := GrantedWorkspace(st, att)
	return grant != workbridgev1.WorkspaceRead && grant != workbridgev1.WorkspaceNone
}

// externalActions reads the external calls of an attempt, oldest first: the ones that are done, and the first whose end is not known for certain.
func externalActions(executionID string, calls []ToolCall, tools []StoredTool) (done []work.ExternalAction, unfinished work.ExternalAction) {
	settled := map[string]string{}
	latestInvocation := map[string]string{}
	for _, call := range calls {
		if call.ExecutionRequestID != executionID {
			continue
		}
		switch {
		case strings.HasPrefix(call.Outcome, telegramWord):
			settled[call.Digest] = call.Outcome
		case call.External && call.InvocationDigest != "" && !toolDidNotRun(call.Outcome):
			latestInvocation[call.InvocationDigest] = call.Outcome
		}
	}
	for _, call := range calls {
		if call.ExecutionRequestID != executionID || !call.External {
			continue
		}
		outcome := call.Outcome
		if strings.HasPrefix(outcome, telegramWord) {
			if outcome != TelegramAuthorized {
				continue // the grant stands for its write
			}
			outcome = settled[call.Digest]
		}
		switch {
		case toolDidNotRun(outcome), outcome == telegramFailed, outcome == telegramNotSent:
		case outcome == ToolExitFailed && latestInvocation[call.InvocationDigest] == ToolSucceeded:
		case outcome == ToolSucceeded, strings.HasPrefix(outcome, telegramConfirmed):
			done = append(done, actionKind(call, tools))
		case unfinished == "":
			unfinished = actionKind(call, tools)
		}
	}
	return done, unfinished
}

// toolDidNotRun reports outcomes that give no evidence about a command's execution.
func toolDidNotRun(outcome string) bool {
	return outcome == ToolNotStarted || outcome == ToolNotPermitted || outcome == ToolBadArguments || strings.HasPrefix(outcome, "check_")
}

// GitSubcommand returns what a git command of a role does ("commit", "push"), "" for a command of another program. The roles run git without the
// hooks of the repository, whose content an agent may change (D-242); that one option is passed over, and with any other before the subcommand the
// command is not understood, because an option of git can start a program of its own.
func GitSubcommand(command string) string {
	words := strings.Fields(command)
	if len(words) < 2 || words[0] != "git" {
		return ""
	}
	if words = words[1:]; len(words) > 2 && words[0] == "-c" && words[1] == "core.hooksPath=/dev/null" {
		words = words[2:]
	}
	if strings.HasPrefix(words[0], "-") {
		return ""
	}
	return words[0]
}

// actionKind names an external call by what its command does, never by the name its author gave it.
func actionKind(call ToolCall, tools []StoredTool) work.ExternalAction {
	if strings.HasPrefix(call.Outcome, telegramWord) {
		return work.ExternalTelegram
	}
	for _, t := range tools {
		if t.Digest != call.Digest {
			continue
		}
		return CommandAction(t.Tool.Command)
	}
	return work.ExternalCommand
}

// CommandAction classifies an external command the same way before a call and when replaying the journal.
func CommandAction(command string) work.ExternalAction {
	words := strings.Fields(command)
	switch {
	case GitSubcommand(command) == "push":
		return work.ExternalGitHubPush
	case len(words) > 2 && words[0] == "gh" && words[1] == "repo" && words[2] == "create":
		return work.ExternalGitHubRepo
	default:
		return work.ExternalCommand
	}
}
