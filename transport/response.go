package transport

import (
	"encoding/json"
	"errors"
)

var errNotObject = errors.New("response body is not a JSON object")

// ExtractResponseToolCalls pulls tool calls directly out of a non-streaming
// response — the model's own decision for this turn, before the agent has
// had any chance to act on it. This is distinct from ExtractToolCalls,
// which only ever sees a tool call after the agent already executed it and
// echoed it back as request history; this is the one point in the pipeline
// where a tool call is visible before execution. For a streaming response,
// StreamAssembler.ResponseBody builds an equivalent body from the stream's
// tool-call events.
//
// Every response shape is read, whatever the provider: a gateway can serve
// one provider's API under another's host name, and an agent picks the API
// (Chat Completions or Responses) per request, so the shape is a property
// of the body, not of the upstream. The provider argument is ignored and
// kept only for compatibility.
//
//   - Chat Completions: choices[].message.tool_calls (functions and custom
//     tools), and the legacy choices[].message.function_call
//   - Responses API: output[] items the agent executes (see responsesCall)
//   - Anthropic Messages: content[] tool_use blocks
//
// Keys are matched exactly, as the SDKs match them (see jsonx.go).
func ExtractResponseToolCalls(_ Provider, body []byte) ([]ToolCall, error) {
	top, ok := asObj(body)
	if !ok {
		return nil, errNotObject
	}

	var calls []ToolCall
	if choices, ok := asArr(top["choices"]); ok {
		for i, raw := range choices {
			c, _ := asObj(raw)
			msg, _ := asObj(c["message"])
			for _, tc := range chatMessageToolCalls(msg) {
				tc.Choice = i
				calls = append(calls, tc)
			}
		}
	}
	if output, ok := asArr(top["output"]); ok {
		for _, raw := range output {
			item, _ := asObj(raw)
			if tc, ok := responsesCall(item); ok {
				calls = append(calls, tc)
			}
		}
	}
	if content, ok := asArr(top["content"]); ok {
		calls = append(calls, anthropicToolUses(content)...)
	}
	var places []place
	if json.Unmarshal(top[placesKey], &places) == nil && len(places) == len(calls) {
		for i, p := range places {
			calls[i].Choice, calls[i].Variant = p.Choice, p.Variant
		}
	}
	return calls, nil
}

// placesKey is where StreamAssembler.ResponseBody says what the provider's
// format has no room for: the Choice and Variant of each call, in order.
const placesKey = "stoplog_places"

type place struct {
	Choice  int
	Variant bool
}

// chatMessageToolCalls reads a Chat Completions assistant message's
// tool_calls and legacy function_call. An entry too malformed to read still
// yields a ToolCall (with an empty name), so a policy with an allowlist
// flags it rather than skipping it.
func chatMessageToolCalls(msg jobj) []ToolCall {
	var calls []ToolCall
	if tcs, ok := asArr(msg["tool_calls"]); ok {
		for _, raw := range tcs {
			tc, _ := asObj(raw)
			if isCustomCall(tc.str("type"), tc.present("custom"), tc.present("function")) {
				custom, _ := asObj(tc["custom"])
				calls = append(calls, ToolCall{
					ID:        tc.str("id"),
					Name:      custom.str("name"),
					Arguments: quoteText(custom.text("input")),
				})
				continue
			}
			fn, _ := asObj(tc["function"])
			calls = append(calls, ToolCall{
				ID:        tc.str("id"),
				Name:      fn.str("name"),
				Arguments: json.RawMessage(fn.text("arguments")),
			})
		}
	}
	if msg.present("function_call") {
		fn, _ := asObj(msg["function_call"])
		calls = append(calls, ToolCall{Name: fn.str("name"), Arguments: json.RawMessage(fn.text("arguments"))})
	}
	return calls
}

// isCustomCall reports whether an entry of tool_calls is a call to a custom
// tool, {"type":"custom","custom":{name, input}}, whose input is free text,
// and not one to a function. A gateway may leave the type out.
func isCustomCall(typ string, hasCustom, hasFunction bool) bool {
	return hasCustom && (typ == "custom" || !hasFunction)
}

// anthropicToolUses reads the tool_use blocks of an Anthropic content array.
func anthropicToolUses(content []json.RawMessage) []ToolCall {
	var calls []ToolCall
	for _, raw := range content {
		b, _ := asObj(raw)
		if b.str("type") == "tool_use" {
			calls = append(calls, ToolCall{ID: b.str("id"), Name: b.str("name"), Arguments: b["input"]})
		}
	}
	return calls
}
