package fakecli

import (
	"encoding/json"
	"regexp"
)

// isTabletopSchema recognises the schema of a scenario run of the check of an instruction (IMPL-067 slice 9C-2): the
// signals observed, and nothing else. It is tested before the plain reply schema.
func isTabletopSchema(props map[string]json.RawMessage) bool {
	return has(props, "observed") && len(props) == 1
}

var tabletopSignalRe = regexp.MustCompile(`(?m)^- signal ([a-z0-9][a-z0-9._-]*):`)

// buildTabletop answers a scenario run without a model: it reports every signal the prompt lists, so a check run on the
// fake executor passes. It reads the prompt Core writes ([poolsetup.ContextBuilder.ScenarioPrompts]) and judges nothing
// (INV-08); the verdict of the set is Core's.
func buildTabletop(userPrompt string) map[string][]string {
	observed := []string{}
	for _, m := range tabletopSignalRe.FindAllStringSubmatch(userPrompt, -1) {
		observed = append(observed, m[1])
	}
	return map[string][]string{"observed": observed}
}
