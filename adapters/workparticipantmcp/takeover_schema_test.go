package workparticipantmcp

import (
	"encoding/json"
	"testing"
)

// TestDelegatePartSchemaOffersAfterItemsAsOptional: a delegate part of the participant tools offers afterItems as an optional
// property, the same way as after (IMPL-071, F8).
func TestDelegatePartSchemaOffersAfterItemsAsOptional(t *testing.T) {
	raw, err := json.Marshal(actionObjectSchema())
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	part := doc["properties"].(map[string]any)["parts"].(map[string]any)["items"].(map[string]any)
	props := part["properties"].(map[string]any)
	if _, ok := props["afterItems"]; !ok {
		t.Fatal("the part has no afterItems")
	}
	required, _ := part["required"].([]any)
	for _, v := range required {
		if v == "afterItems" {
			t.Fatal("afterItems is required, want optional")
		}
	}
}
