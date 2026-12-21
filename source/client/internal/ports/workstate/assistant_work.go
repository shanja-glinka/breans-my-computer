package workstate

import (
	"context"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workconvv1"
)

// AssistantWorkJournal is Workcore's durable input and delivery-outcome boundary.
type AssistantWorkJournal interface {
	ApplyWorkInput(context.Context, workbridgev1.WorkInput) (workbridgev1.WorkInputAck, error)
	ApplyWorkPublicationRejection(context.Context, workconvv1.RejectedReceipt) (workconvv1.WorkPublicationAck, error)
}

// AssistantWorkOutcomes is Messenger's durable wake and assignment boundary.
type AssistantWorkOutcomes interface {
	RecordWorkAttempt(context.Context, workconvv1.WakeAttemptReceipt) (workconvv1.WakeAttemptAck, error)
	RecordWakeOutcome(context.Context, workconvv1.WakeOutcome) (workconvv1.WakeOutcomeAck, error)
	BindWorkAssignment(context.Context, workconvv1.BindAssignment) (workconvv1.BindAck, error)
}
