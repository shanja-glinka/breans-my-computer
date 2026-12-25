package roletoolrun

import (
	"context"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/meetingv1"
	orchv1 "github.com/shanja-glinka/agent-threads/services/main/internal/wire/orchv1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/workruntime"
)

// meetingUnconfirmed is what a helper's agent reads when the server sent no basis for a meeting command: it is older than the
// command, or the run is not a helper of the owner's own request.
const meetingUnconfirmed = "Meeting commands run only for the owner's own computer task with a skill, confirmed by the server, and this run has no such confirmation, so nothing was run. Tell the owner to update Breans — My Computer and ask again."

// BindMeetingCall gives the run of a meeting command of a helper the basis the server froze for it (IMPL-117): the scope of
// the conversation and agent and the owner's links. Any other command is left as it is. Without a valid scope the meeting
// command does not run; the refusal says what to do.
func BindMeetingCall(ctx context.Context, command string, parent *orchv1.LoopParent) (bound context.Context, refusal string) {
	if meetingv1.Operation(command) == "" {
		return ctx, ""
	}
	if parent == nil || !meetingv1.ValidPersonalScope(parent.MeetingScope) {
		return ctx, meetingUnconfirmed
	}
	return workruntime.WithMeetingBasis(ctx, workruntime.MeetingBasis{
		Scope: parent.MeetingScope, OwnerLinks: meetingv1.DecodeLinks(parent.MeetingLinks),
	}), ""
}
