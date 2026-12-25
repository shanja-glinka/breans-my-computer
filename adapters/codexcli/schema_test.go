package codexcli

import (
	"encoding/json"
	"testing"
)

func TestStrictSchemaClosesNestedObjects(t *testing.T) {
	const turn = `{"type":"object","required":["position"],"properties":{"position":{"type":"string"},"publicReply":{"type":"object","required":["text"],"properties":{"text":{"type":"string"},"sources":{"type":"array","items":{"type":"object","required":["id"],"properties":{"id":{"type":"string"},"note":{"type":"string"}}}}}}}}`
	for name, input := range map[string]json.RawMessage{"turn": json.RawMessage(turn), "naming": json.RawMessage(`{"type":"object","required":["title"],"properties":{"title":{"type":"string"}}}`)} {
		t.Run(name, func(t *testing.T) {
			original := string(input)
			output, err := StrictSchema(input)
			if err != nil {
				t.Fatal(err)
			}
			var value map[string]any
			if err = json.Unmarshal(output, &value); err != nil {
				t.Fatal(err)
			}
			var check func(any)
			check = func(v any) {
				switch n := v.(type) {
				case map[string]any:
					if props, ok := n["properties"].(map[string]any); ok {
						if n["additionalProperties"] != false || len(n["required"].([]any)) != len(props) {
							t.Fatal("open/incomplete object", n)
						}
					}
					for _, child := range n {
						check(child)
					}
				case []any:
					for _, child := range n {
						check(child)
					}
				}
			}
			check(value)
			if string(input) != original {
				t.Fatal("product schema mutated")
			}
			if name == "turn" {
				props := value["properties"].(map[string]any)
				if props["publicReply"].(map[string]any)["anyOf"] == nil {
					t.Fatal("optional reply lost null representation")
				}
			}
		})
	}
}
