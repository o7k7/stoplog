package transport

import (
	"encoding/json"
)

// ToolDefinition is one tool as a request offers it to the model: its
// name, what the model is told it does, and everything else about it (its
// parameters above all), in a form that compares equal whenever the
// definition is the same.
type ToolDefinition struct {
	Name        string
	Description string
	// Rest is the definition without its name and its description, as
	// JSON with sorted keys. Two definitions with the same parameters have
	// the same Rest however the request happened to write them.
	Rest []byte
}

// notDefinition are the keys of a tool's entry that are not part of what
// the tool is: its name and description are kept apart, and cache_control
// says how the provider may cache the request, which an agent may change
// from one request to the next without changing any tool.
var notDefinition = []string{"name", "description", "cache_control"}

// ExtractToolDefinitions reads the tools a request offers, from the raw
// "tools" (and legacy "functions") values of its body. Every shape is read:
//
//   - Chat Completions: {"type":"function","function":{name, description, parameters}}
//     and {"type":"custom","custom":{name, description, format}}
//   - Responses API and legacy functions: {name, description, parameters}
//   - Anthropic Messages: {name, description, input_schema}
//
// A tool the provider runs itself has a type and often no name
// (web_search, file_search, mcp); it is named by its type, with its
// server_label when it has one, so that a change to it is noticed too. An
// entry without any of these is skipped.
func ExtractToolDefinitions(raw ...json.RawMessage) []ToolDefinition {
	var defs []ToolDefinition
	for _, list := range raw {
		var entries []any
		if len(list) == 0 || json.Unmarshal(list, &entries) != nil {
			continue
		}
		for _, entry := range entries {
			tool, _ := entry.(map[string]any)
			if tool == nil {
				continue
			}
			// Chat Completions nests the definition one level down.
			inner, _ := tool["function"].(map[string]any)
			if custom, _ := tool["custom"].(map[string]any); custom != nil && (inner == nil || tool["type"] == "custom") {
				inner = custom
			}
			name, _ := tool["name"].(string)
			description, _ := tool["description"].(string)
			if inner != nil {
				if n, _ := inner["name"].(string); n != "" {
					name = n
				}
				if d, _ := inner["description"].(string); d != "" {
					description = d
				}
			}
			if name == "" {
				name, _ = tool["type"].(string)
				if label, _ := tool["server_label"].(string); name != "" && label != "" {
					name += ":" + label
				}
			}
			if name == "" {
				continue
			}
			for _, key := range notDefinition {
				delete(tool, key)
				delete(inner, key)
			}
			rest, err := json.Marshal(tool) // map keys come out sorted
			if err != nil {
				continue
			}
			defs = append(defs, ToolDefinition{Name: name, Description: description, Rest: rest})
		}
	}
	return defs
}
