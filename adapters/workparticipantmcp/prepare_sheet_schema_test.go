package workparticipantmcp

import (
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
)

// NOT ESTABLISHED 2 of the review of IMPL-078: on the native route every catalogue of the participant skills (the roles, the cooperator, the
// representative; the files, the journal of decisions and the handoff in any mix) offers the model the window of an ask: work_prepare declares
// "sheet" in its action, so the model sees it and an ask with a window is taken (see the scenario of the routes in workruntime). The routes
// whose output is a strict schema do not declare it (see TestWhichRoutesOfWorkCanOfferAWindow in workruntime).
func TestEveryNativeCatalogueDeclaresTheWindowOfAnAsk(t *testing.T) {
	t.Parallel()
	for _, files := range []bool{false, true} {
		for _, decisions := range []bool{false, true} {
			for _, handoff := range []bool{false, true} {
				schema := prepareSchemaOf(orchestration.WorkToolOptions{Files: files, Decisions: decisions, Handoff: handoff})
				properties, _ := schema["properties"].(map[string]any)
				action, _ := properties["action"].(map[string]any)
				actionProperties, _ := action["properties"].(map[string]any)
				sheet, ok := actionProperties["sheet"].(map[string]any)
				if !ok || sheet["description"] == "" {
					t.Errorf("files=%v decisions=%v handoff=%v: work_prepare does not declare the window of an ask", files, decisions, handoff)
				}
			}
		}
	}
}
