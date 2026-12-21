package codexcli

import (
	"encoding/json"
	"sort"
)

// strictSchema adapts the product schema to the provider's closed-object
// Structured Outputs subset. Optional properties become required nullable
// values; the product validator remains the authority for accepted results.
func strictSchema(raw json.RawMessage) (json.RawMessage, error) {
	var schema map[string]any
	if err := json.Unmarshal(raw, &schema); err != nil {
		return nil, err
	}
	closeSchema(schema)
	return json.Marshal(schema)
}

func closeSchema(schema map[string]any) {
	if props, ok := schema["properties"].(map[string]any); ok {
		required := map[string]bool{}
		if names, ok := schema["required"].([]any); ok {
			for _, name := range names {
				if s, ok := name.(string); ok {
					required[s] = true
				}
			}
		}
		names := make([]string, 0, len(props))
		for name, value := range props {
			names = append(names, name)
			if child, ok := value.(map[string]any); ok {
				closeSchema(child)
				if !required[name] {
					props[name] = map[string]any{"anyOf": []any{child, map[string]any{"type": "null"}}}
				}
			}
		}
		sort.Strings(names)
		schema["required"], schema["additionalProperties"] = names, false
	}
	for _, key := range []string{"items", "$defs", "definitions"} {
		if child, ok := schema[key].(map[string]any); ok {
			if key == "items" {
				closeSchema(child)
			} else {
				for _, value := range child {
					if nested, ok := value.(map[string]any); ok {
						closeSchema(nested)
					}
				}
			}
		}
	}
	for _, key := range []string{"anyOf", "allOf", "oneOf"} {
		if children, ok := schema[key].([]any); ok {
			for _, value := range children {
				if child, ok := value.(map[string]any); ok {
					closeSchema(child)
				}
			}
		}
	}
}
