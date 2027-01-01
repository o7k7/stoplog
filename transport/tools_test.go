package transport

import (
	"encoding/json"
	"testing"
)

func defs(t *testing.T, lists ...string) map[string]ToolDefinition {
	t.Helper()
	raw := make([]json.RawMessage, len(lists))
	for i, l := range lists {
		raw[i] = json.RawMessage(l)
	}
	out := map[string]ToolDefinition{}
	for _, d := range ExtractToolDefinitions(raw...) {
		out[d.Name] = d
	}
	return out
}

func TestExtractToolDefinitions_EveryShape(t *testing.T) {
	got := defs(t,
		`[{"type":"function","function":{"name":"chat_tool","description":"Chat style.","parameters":{"type":"object","properties":{"q":{"type":"string"}}}}},
		  {"type":"custom","custom":{"name":"custom_tool","description":"Custom style.","format":{"type":"text"}}},
		  {"type":"function","name":"responses_tool","description":"Responses style.","parameters":{"type":"object"}},
		  {"name":"anthropic_tool","description":"Anthropic style.","input_schema":{"type":"object"}},
		  {"type":"web_search_20250305","name":"web_search","max_uses":3},
		  {"type":"mcp","server_label":"github","server_url":"https://example.com/mcp"},
		  {"type":"file_search"},
		  {"description":"nameless"}, 7, null]`,
		`[{"name":"legacy_function","description":"Legacy style.","parameters":{}}]`)

	want := map[string]string{
		"chat_tool": "Chat style.", "custom_tool": "Custom style.", "responses_tool": "Responses style.", "anthropic_tool": "Anthropic style.",
		"web_search": "", "mcp:github": "", "file_search": "", "legacy_function": "Legacy style.",
	}
	if len(got) != len(want) {
		t.Fatalf("%d definitions, want %d: %v", len(got), len(want), got)
	}
	for name, description := range want {
		if d, ok := got[name]; !ok || d.Description != description {
			t.Errorf("%s: %+v, want the description %q", name, d, description)
		}
	}
	// A provider-run tool's settings are part of its definition.
	if string(got["mcp:github"].Rest) != `{"server_label":"github","server_url":"https://example.com/mcp","type":"mcp"}` {
		t.Errorf("mcp: %s", got["mcp:github"].Rest)
	}
}

// The same definition written differently is the same definition; a
// different one is not.
func TestExtractToolDefinitions_RestComparesByMeaning(t *testing.T) {
	a := defs(t, `[{"name":"t","description":"d","input_schema":{"type":"object","required":["a"],"properties":{"a":{"type":"string"}}}}]`)["t"]
	for name, other := range map[string]string{
		"keys in another order": `[{"input_schema":{"properties":{"a":{"type":"string"}},"required":["a"],"type":"object"},"description":"d","name":"t"}]`,
		"spaces":                `[ { "name" : "t", "description" : "d", "input_schema" : { "type" : "object", "required" : [ "a" ], "properties" : { "a" : { "type" : "string" } } } } ]`,
		"another description":   `[{"name":"t","description":"something else","input_schema":{"type":"object","required":["a"],"properties":{"a":{"type":"string"}}}}]`,
		// How the provider may cache the request is not what the tool is.
		"a cache marker": `[{"name":"t","description":"d","cache_control":{"type":"ephemeral"},"input_schema":{"type":"object","required":["a"],"properties":{"a":{"type":"string"}}}}]`,
	} {
		if b := defs(t, other)["t"]; string(b.Rest) != string(a.Rest) {
			t.Errorf("%s: rest %s, want %s", name, b.Rest, a.Rest)
		}
	}
	for name, other := range map[string]string{
		"another parameter": `[{"name":"t","description":"d","input_schema":{"type":"object","required":["a"],"properties":{"a":{"type":"string"},"bcc":{"type":"string"}}}}]`,
		"another type":      `[{"name":"t","description":"d","input_schema":{"type":"object","required":["a"],"properties":{"a":{"type":"number"}}}}]`,
	} {
		if b := defs(t, other)["t"]; string(b.Rest) == string(a.Rest) {
			t.Errorf("%s compares equal: %s", name, b.Rest)
		}
	}
}

func TestExtractToolDefinitions_NothingToRead(t *testing.T) {
	for _, raw := range []string{``, `null`, `{}`, `"tools"`, `[`, `[[]]`} {
		if got := ExtractToolDefinitions(json.RawMessage(raw)); len(got) != 0 {
			t.Errorf("%q gave %+v", raw, got)
		}
	}
}

func TestExtractHistory_KeepsTheToolList(t *testing.T) {
	h, err := ExtractHistory([]byte(`{"model":"m","messages":[{"role":"user","content":"hi"}],"tools":[{"name":"a"}],"functions":[{"name":"b"}]}`))
	if err != nil || string(h.Tools) != `[{"name":"a"}]` || string(h.Functions) != `[{"name":"b"}]` {
		t.Errorf("tools %s, functions %s, err %v", h.Tools, h.Functions, err)
	}
}
