package roletoolrun

import (
	"context"
	"strings"

	orchv1 "github.com/shanja-glinka/agent-threads/services/main/internal/wire/orchv1"
)

type personalActionKey struct{}

type fileChangeKey struct{}

type fileChangeCall struct{ run, words string }

// WithFileChange carries the run of the assistant and the server's words for this authorized invocation only.
func WithFileChange(ctx context.Context, run, words string) context.Context {
	if len(words) > 4<<10 || strings.ContainsRune(words, 0) {
		words = ""
	}
	return context.WithValue(ctx, fileChangeKey{}, fileChangeCall{run: run, words: words})
}

// personalUnconfirmed is what a helper's agent reads when an action of the personal assistant is asked for outside a helper of a
// personal conversation.
const personalUnconfirmed = "This action runs only for the owner's own request in their personal conversation, through a computer task with the skill, and this run is not one, so nothing was run. Say so in your report."

// BindSkillCall gives the run of a command of a skill what the server froze for its helper: the basis of a meeting command, or, for an
// action of the personal assistant (D-223 item 6), the mark without which its program refuses. The mark is given to a helper with a
// working folder alone; the server then checks the owner's request for the very call before it runs. Any other command is left as it is.
func BindSkillCall(ctx context.Context, command string, parent *orchv1.LoopParent) (bound context.Context, refusal string) {
	if !orchv1.PersonalAction(command) && !orchv1.ChangesFiles(command) && !orchv1.SendsDemand(command) {
		return BindMeetingCall(ctx, command, parent)
	}
	if parent == nil || !parent.Workspace || parent.TaskID == "" {
		return ctx, personalUnconfirmed
	}
	return context.WithValue(ctx, personalActionKey{}, parent.TaskID), ""
}

// personalAction is the request of the owner the run acts for, empty for any other run.
func personalAction(ctx context.Context) string {
	request, _ := ctx.Value(personalActionKey{}).(string)
	return request
}

// DemandRequest returns the server-bound personal task for the guarded registry call.
func DemandRequest(ctx context.Context) string { return personalAction(ctx) }
