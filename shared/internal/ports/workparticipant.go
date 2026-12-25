package ports

import "github.com/shanja-glinka/agent-threads/services/main/internal/wire/workskillv1"

const (
	// WorkParticipantSkillsVersionV1 is the pinned version of the native participant skill catalog.
	WorkParticipantSkillsVersionV1 = workskillv1.CatalogVersionV1
	// WorkSkillListV1 is the native tool name that reads the attempt's primary participant/task list.
	WorkSkillListV1 = "work_list"
	// WorkSkillReadV1 is the native tool name that reads a versioned Work source or result.
	WorkSkillReadV1 = "work_read"
	// WorkSkillReceiptV1 is the native tool name that recovers the receipt of an uncertain request.
	WorkSkillReceiptV1 = "work_receipt"
	// WorkSkillSendV1 is the native tool name that sends a participant message.
	WorkSkillSendV1 = "work_send"
	// WorkSkillConditionV1 is the native tool name that records a condition.
	WorkSkillConditionV1 = "work_condition"
	// WorkSkillPrepareV1 is the native tool name that stages an action for trusted end-of-turn application.
	WorkSkillPrepareV1 = "work_prepare"
	// WorkSkillCancelV1 is the native tool name that cancels this attempt's staged action.
	WorkSkillCancelV1 = "work_cancel"
)

// WorkAttemptRef binds a native Work skill call to the immutable Work request
// admitted for one participant attempt. Work admission supplies this value;
// the participant's model does not select it.
type WorkAttemptRef = workskillv1.AttemptRef

// WorkParticipantSkillsV1 returns a fresh copy of the exact native participant tool catalog selected by admission.
func WorkParticipantSkillsV1() []string {
	return workskillv1.SkillNamesV1()
}
