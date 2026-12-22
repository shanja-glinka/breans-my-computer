package workruntime

import (
	"context"
	"slices"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/meetingv1"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// MeetingBasis is what a run of "workcore meeting" may act for (IMPL-117): the scope the computer confirmed from its own
// state or task, never from the arguments of a call, and the links the owner wrote there.
type MeetingBasis struct {
	Scope      string
	OwnerLinks []meetingv1.Link
}

type meetingBasisKey struct{}

// WithMeetingBasis returns ctx carrying the basis of a run of a meeting command. It is carried apart from [ToolPlace], so a
// runner that sets the place of its run keeps it.
func WithMeetingBasis(ctx context.Context, basis MeetingBasis) context.Context {
	return context.WithValue(ctx, meetingBasisKey{}, basis)
}

// MeetingBasisFrom returns the basis ctx carries.
func MeetingBasisFrom(ctx context.Context) (MeetingBasis, bool) {
	basis, ok := ctx.Value(meetingBasisKey{}).(MeetingBasis)
	return basis, ok
}

// OwnerMeetingLinks lists the links to meetings the owner of the Work wrote in its messages, the newest first. Only the text
// the owner sent counts: not what a participant, an agent or the duty wrote, and not the quotation of a reply.
func OwnerMeetingLinks(state work.State) []meetingv1.Link {
	return meetingv1.OwnerLinks(ownerMessages(state))
}

// OwnerWroteLink reports a link of the owner's messages that match accepts, however many links the owner wrote since.
func OwnerWroteLink(state work.State, match func(link string) bool) bool {
	return slices.ContainsFunc(ownerMessages(state), func(message meetingv1.Message) bool {
		return slices.ContainsFunc(meetingv1.OwnerLinks([]meetingv1.Message{message}), func(link meetingv1.Link) bool { return match(link.URL) })
	})
}

// ownerMessages are the messages the owner of the Work sent, the newest first. They carry no time in the state of a Work.
func ownerMessages(state work.State) []meetingv1.Message {
	if state.Work.OwnerID == "" {
		return nil
	}
	var out []meetingv1.Message
	for _, message := range slices.Backward(state.Messages) {
		if message.AuthorID == state.Work.OwnerID {
			out = append(out, meetingv1.Message{ID: message.ID, Text: message.Text, Seq: message.Seq})
		}
	}
	return out
}
