package work

import (
	"encoding/json"
	"fmt"
	"strings"
)

// Each stage describes the data the current turn can hand in. Only the core's
// authenticated role map selects a step. Text in a user message cannot select it.
func (s State) developmentGuide(it Item) string {
	flow, enabled := s.development()
	if !enabled {
		return ""
	}
	switch {
	case it.AssigneeID == CooperatorID:
		if s.developmentBoard(it) && len(it.DependsOn) == 0 {
			return fmt.Sprintf("Planning. The board has no posts. The initial role is %s.", frameToken(flow.plan))
		}
		if s.developmentBoard(it) {
			return s.developmentOutcome(it, flow)
		}
		return "Coordination. The current item is for handling signals and reading results. The parent board is the place to post tasks." + s.closedProjectExchangeGuide()
	case it.AssigneeID == s.Work.RepresentativeID:
		for _, id := range it.DependsOn {
			if i := s.itemIndex(id); i >= 0 && s.developmentBoard(s.Items[i]) {
				return "Report the board outcome to the owner. " + s.developmentOutcome(s.Items[i], flow)
			}
		}
		return fmt.Sprintf("For a concrete task use delegate once, one part with assigneeId %s, no role. Report verified changes, checks, review and any blockers. A submitted packet, a failed check or an unresolved finding is not success. No implicit permission to publish, merge, deploy or expand access.", frameToken(CooperatorID))
	case it.ReviewOf != "":
		return fmt.Sprintf("Independent review of item %s.", frameToken(it.ReviewOf)) + s.developmentBuildScope(it.ReviewOf)
	case it.FixOf != "":
		return fmt.Sprintf("Correction for item %s. See the latest review findings.", frameToken(it.FixOf)) + s.developmentBuildScope(it.ID)
	case s.developmentPart(it):
		switch it.Role {
		case flow.plan:
			return "Planning. The original request and project constraints are the basis for the plan."
		case flow.verify:
			return "Independent acceptance of the integrated results. Compare with the original request."
		default:
			return "Implementation. The current assignment and accepted dependencies identify the change and checks." + s.developmentBuildScope(it.ID)
		}
	}
	return ""
}

func (s State) developmentBuildScope(itemID string) string {
	task, ok := s.projectBuildTask(itemID, false)
	if !ok {
		return ""
	}
	data, _ := json.Marshal(task)
	return "\nAccepted plan for this part. Apply its file scope and run its check even if the task description was refined:\n" + string(data)
}

func (s State) developmentOutcome(board Item, flow developmentFlow) string {
	const partial = "Report the partial result, unverified conditions and the concrete blocker. Do not delegate again or claim success."
	stage := s.developmentStage(board, flow)
	if stage.outcome == "returned" && board.State != ItemDone {
		ids, _ := json.Marshal(stage.sources)
		reason, _ := frame(board.ID, "return-reason", board.Return.By, "participant", board.Return.Reason, MaxTextBytes)
		return fmt.Sprintf("The representative returned the board. Delegate one correction to role %s with the exact reason in its goal and one independent acceptance to role %s. Required afterItems on both parts: %s. The acceptance must also follow the correction.\n%s", frameToken(flow.build), frameToken(flow.verify), ids, reason)
	}
	if len(stage.tasks) != 0 && board.State != ItemDone {
		var b strings.Builder
		ids, _ := json.Marshal(stage.sources)
		fmt.Fprintf(&b, "Accepted %s. No tasks posted yet. Use a separate delegate on this board. %d tasks to role %s and a final independent verification to role %s. Required afterItems on every part: %s.", stage.outcome, len(stage.tasks), frameToken(flow.build), frameToken(flow.verify), ids)
		for i, task := range stage.tasks {
			data, _ := json.Marshal(task)
			fmt.Fprintf(&b, "\nPart %d, including required after indexes for overlapping files: %s", i, data)
		}
		return b.String()
	}
	switch stage.outcome {
	case "verified":
		return "Independent acceptance returned verified. Report the actual checks and their evidence. Owner acceptance and publication are separate."
	case "changes":
		if len(stage.tasks) == 0 {
			return "Acceptance still has findings after the allowed corrections. " + partial
		}
	}
	return partial
}
