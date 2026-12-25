package workparticipantmcp

import (
	"slices"
	"testing"
)

// TestPrepareOffersReleaseBoxWithNoPropertyOfItsOwn: the action of the cooperator that asks to take the copy of the project away is in the enum of the
// prepared action (IMPL-071, D-143), takes nothing but its name, and the work core refuses it for a turn whose schema is not coop2.
func TestPrepareOffersReleaseBoxWithNoPropertyOfItsOwn(t *testing.T) {
	schema := actionObjectSchema()
	action := schema["properties"].(map[string]any)["action"].(map[string]any)
	if !slices.Contains(action["enum"].([]string), "release_box") {
		t.Fatalf("the action enum has no release_box: %v", action["enum"])
	}
	if !validSchemaArguments([]byte(`{"action":"release_box"}`), schema) {
		t.Fatal("a release_box that names nothing else is refused by the schema")
	}
	if validSchemaArguments([]byte(`{"action":"release_all"}`), schema) {
		t.Fatal("an action the enum does not name passes")
	}
}
