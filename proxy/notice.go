package proxy

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/o7k7/stoplog/transport"
)

// With Config.OnBlock set to BlockWithMessage, a block reaches the agent as
// an ordinary answer instead of an API error: an assistant message with no
// tool calls that says what Stoplog stopped and why. An agent loop ends its
// turn on such an answer and hands the text to its user, where an API error
// makes many agents crash or retry. The model reads the message as part of
// the conversation on the next turn and can try something else.
//
// Nothing gets through that an error would have stopped. When one tool call
// of an answer is blocked, every tool call of that answer is removed: the
// calls of one answer belong together, and telling them apart in a stream
// would mean guessing how each SDK reads it. And whenever a well-formed
// message can't be built (the Responses API, whose conversation state lives
// at the provider; a shape that isn't recognized; a stream cut in a place
// that leaves nothing to append to), the block falls back to the error.

const (
	// BlockWithError answers a block with an API error. The default.
	BlockWithError = "error"
	// BlockWithMessage answers a block with an assistant message.
	BlockWithMessage = "message"

	// noticeMark starts every such message, so that a person or a program
	// reading the conversation can tell Stoplog's words from the model's.
	noticeMark = "[Stoplog]"
	// maxNoticeReason bounds the reason quoted in a message.
	maxNoticeReason = 400
)

// Explainer is optionally implemented by a block's reason to say it in
// words meant for the person using the agent, in place of the log line
// Error returns.
type Explainer interface {
	Notice() string
}

// noticeReason is the reason as it is quoted in a message: one line, no
// control characters, bounded. It is built from what a check found in the
// model's own output or in the conversation, so it puts nothing in front of
// the model that wasn't there already; it is cleaned because it will be
// read by a person as well.
func noticeReason(reason error) string {
	text := ""
	switch r := reason.(type) {
	case nil:
	case Explainer:
		text = r.Notice()
	default:
		text = r.Error()
	}
	text = strings.Join(strings.FieldsFunc(text, func(r rune) bool {
		return unicode.IsControl(r) || r == '\u2028' || r == '\u2029'
	}), " ")
	text = strings.TrimSpace(text)
	if text == "" {
		return "a policy check"
	}
	if runes := []rune(text); len(runes) > maxNoticeReason {
		text = string(runes[:maxNoticeReason]) + "..."
	}
	return text
}

// answerNotice is the message for a tool call stopped in the model's answer.
func answerNotice(reason error) string {
	return fmt.Sprintf("%s A tool call in this answer was blocked, so none of the answer's tool calls ran. Reason: %s", noticeMark, noticeReason(reason))
}

// requestNotice is the message for a request that was not forwarded.
func requestNotice(reason error) string {
	return fmt.Sprintf("%s This request was not sent to the model. Reason: %s", noticeMark, noticeReason(reason))
}

// decodeObject reads a JSON object for rewriting. Numbers keep their text,
// so that an id or a count comes out as it went in.
func decodeObject(body []byte) (map[string]any, bool) {
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	var top map[string]any
	if dec.Decode(&top) != nil || top == nil {
		return nil, false
	}
	return top, true
}

// messageBody turns a non-streaming answer into one that carries notice
// and no tool call. ok is false when body is not a Chat Completions or an
// Anthropic Messages answer, or when a tool call would still be readable
// in the result; the caller then blocks with an error.
func messageBody(body []byte, notice string) (out []byte, ok bool) {
	top, isObject := decodeObject(body)
	if !isObject {
		return nil, false
	}
	// The Responses API keeps the conversation at the provider, which
	// would go on expecting the result of a call the agent never saw.
	if _, responses := top["output"]; responses {
		return nil, false
	}

	switch {
	case isList(top["choices"]):
		changed := false
		for _, raw := range top["choices"].([]any) {
			choice, _ := raw.(map[string]any)
			message, _ := choice["message"].(map[string]any)
			if message == nil {
				continue
			}
			delete(message, "tool_calls")
			delete(message, "function_call")
			if text, _ := message["content"].(string); text != "" {
				message["content"] = text + "\n\n" + notice
			} else {
				message["content"] = notice
			}
			choice["finish_reason"] = "stop"
			changed = true
		}
		if !changed {
			return nil, false
		}
	case isList(top["content"]) && top["type"] == "message":
		kept := []any{}
		afterText := false
		for _, raw := range top["content"].([]any) {
			block, _ := raw.(map[string]any)
			if block != nil && block["type"] == "tool_use" {
				continue
			}
			if text, _ := block["text"].(string); block != nil && block["type"] == "text" && text != "" {
				afterText = true
			}
			kept = append(kept, raw)
		}
		// Clients join an answer's text blocks, so the notice starts a new
		// paragraph after the model's own text, as it does in a stream.
		if afterText {
			notice = "\n\n" + notice
		}
		top["content"] = append(kept, map[string]any{"type": "text", "text": notice})
		top["stop_reason"] = "end_turn"
	default:
		return nil, false
	}

	out, err := json.Marshal(top)
	if err != nil {
		return nil, false
	}
	// The same reader that found the tool call must now find none.
	if calls, err := transport.ExtractResponseToolCalls("", out); err != nil || len(calls) > 0 {
		return nil, false
	}
	return out, true
}

func isList(v any) bool {
	_, ok := v.([]any)
	return ok
}

// sseEvents splits held stream bytes into complete events.
func sseEvents(b []byte) [][]byte {
	var events [][]byte
	for len(b) > 0 {
		n, _ := sseEventLen(b, 0)
		if n == 0 {
			break
		}
		events = append(events, b[:n])
		b = b[n:]
	}
	return events
}

func sseData(v any) []byte {
	data, _ := json.Marshal(v)
	return append(append([]byte("data: "), data...), "\n\n"...)
}

func sseNamed(event string, v any) []byte {
	return append([]byte("event: "+event+"\n"), sseData(v)...)
}

// messageEvents builds the events that end a stream with notice in place
// of the tool calls held back from it. held is what was withheld, starting
// with the first tool-call event; afterText says that text has already
// gone out, so the notice starts a new paragraph. ok is false when the
// stream gives nothing well-formed to append to.
func messageEvents(format transport.StreamFormat, held []byte, notice string, afterText bool) (out []byte, ok bool) {
	events := sseEvents(held)
	if len(events) == 0 {
		return nil, false
	}
	if afterText {
		notice = "\n\n" + notice
	}
	switch format {
	case transport.FormatChat:
		return chatMessageEvents(events, notice)
	case transport.FormatAnthropic:
		return anthropicMessageEvents(events, notice)
	}
	return nil, false
}

// chatMessageEvents continues a Chat Completions stream: a chunk with the
// notice as text, a chunk that ends the choice normally, and the end
// marker. The chunks carry the stream's own id, model and time, taken from
// the first chunk held, since some clients insist on them.
func chatMessageEvents(events [][]byte, notice string) ([]byte, bool) {
	_, data, hasData := sseFields(events[0])
	first, isObject := decodeObject(data)
	if !hasData || !isObject || !isList(first["choices"]) {
		return nil, false
	}
	index := any(0)
	if choices := first["choices"].([]any); len(choices) > 0 {
		if choice, _ := choices[0].(map[string]any); choice != nil && choice["index"] != nil {
			index = choice["index"]
		}
	}
	chunk := func(delta map[string]any, finish any) map[string]any {
		c := map[string]any{
			"object":  "chat.completion.chunk",
			"choices": []any{map[string]any{"index": index, "delta": delta, "finish_reason": finish}},
		}
		for _, key := range []string{"id", "model", "created", "system_fingerprint"} {
			if v, present := first[key]; present {
				c[key] = v
			}
		}
		return c
	}
	var out []byte
	out = append(out, sseData(chunk(map[string]any{"content": notice}, nil))...)
	out = append(out, sseData(chunk(map[string]any{}, "stop"))...)
	out = append(out, "data: [DONE]\n\n"...)
	return out, true
}

// anthropicMessageEvents continues an Anthropic Messages stream: a text
// block with the notice at the index the first tool call would have had,
// then the events that end the message normally. The message's start must
// already have gone out, which it has when the first event held is the
// start of a content block. The usage figures are the stream's own, taken
// from the message_delta that was held.
func anthropicMessageEvents(events [][]byte, notice string) ([]byte, bool) {
	_, data, hasData := sseFields(events[0])
	first, isObject := decodeObject(data)
	if !hasData || !isObject || first["type"] != "content_block_start" {
		return nil, false
	}
	index, isNumber := first["index"].(json.Number)
	if !isNumber {
		return nil, false
	}

	usage := any(map[string]any{"output_tokens": 0})
	for _, ev := range events[1:] {
		if _, data, hasData := sseFields(ev); hasData && bytes.Contains(data, []byte(`"message_delta"`)) {
			if delta, isObject := decodeObject(data); isObject && delta["type"] == "message_delta" {
				if u, _ := delta["usage"].(map[string]any); u != nil {
					usage = u
				}
			}
		}
	}

	var out []byte
	out = append(out, sseNamed("content_block_start", map[string]any{
		"type": "content_block_start", "index": index, "content_block": map[string]any{"type": "text", "text": ""}})...)
	out = append(out, sseNamed("content_block_delta", map[string]any{
		"type": "content_block_delta", "index": index, "delta": map[string]any{"type": "text_delta", "text": notice}})...)
	out = append(out, sseNamed("content_block_stop", map[string]any{"type": "content_block_stop", "index": index})...)
	out = append(out, sseNamed("message_delta", map[string]any{
		"type": "message_delta", "delta": map[string]any{"stop_reason": "end_turn", "stop_sequence": nil}, "usage": usage})...)
	out = append(out, sseNamed("message_stop", map[string]any{"type": "message_stop"})...)
	return out, true
}

// requestAPI says which API a request is for, by its path: the two whose
// answers Stoplog can write itself, or FormatUnknown.
func requestAPI(r *http.Request) transport.StreamFormat {
	switch path := strings.TrimRight(r.URL.Path, "/"); {
	case strings.HasSuffix(path, "/chat/completions"):
		return transport.FormatChat
	case strings.HasSuffix(path, "/messages"):
		return transport.FormatAnthropic
	}
	return transport.FormatUnknown
}

// writeMessage answers a request that is not forwarded with an assistant
// message, in the shape and the mode (streamed or not) the request asked
// for. It reports false, having written nothing, when the request is for
// an API whose answers it can't write.
func writeMessage(w http.ResponseWriter, r *http.Request, body []byte, notice string) bool {
	api := requestAPI(r)
	if r.Method != http.MethodPost || api == transport.FormatUnknown {
		return false
	}
	model := ""
	if top, ok := decodeObject(body); ok {
		model, _ = top["model"].(string)
	}
	id := strconv.FormatInt(time.Now().UnixNano(), 36)
	streamed := requestsStream(body)

	var out []byte
	switch {
	case api == transport.FormatChat && !streamed:
		out, _ = json.Marshal(map[string]any{
			"id": "chatcmpl-stoplog-" + id, "object": "chat.completion", "created": time.Now().Unix(), "model": model,
			"choices": []any{map[string]any{"index": 0, "finish_reason": "stop",
				"message": map[string]any{"role": "assistant", "content": notice}}},
			"usage": map[string]any{"prompt_tokens": 0, "completion_tokens": 0, "total_tokens": 0},
		})
	case api == transport.FormatChat:
		chunk := func(delta map[string]any, finish any) []byte {
			return sseData(map[string]any{
				"id": "chatcmpl-stoplog-" + id, "object": "chat.completion.chunk", "created": time.Now().Unix(), "model": model,
				"choices": []any{map[string]any{"index": 0, "delta": delta, "finish_reason": finish}},
			})
		}
		out = append(out, chunk(map[string]any{"role": "assistant", "content": ""}, nil)...)
		out = append(out, chunk(map[string]any{"content": notice}, nil)...)
		out = append(out, chunk(map[string]any{}, "stop")...)
		out = append(out, "data: [DONE]\n\n"...)
	default:
		message := map[string]any{
			"id": "msg_stoplog_" + id, "type": "message", "role": "assistant", "model": model,
			"content": []any{}, "stop_reason": nil, "stop_sequence": nil,
			"usage": map[string]any{"input_tokens": 0, "output_tokens": 0},
		}
		if !streamed {
			message["content"] = []any{map[string]any{"type": "text", "text": notice}}
			message["stop_reason"] = "end_turn"
			out, _ = json.Marshal(message)
			break
		}
		out = append(out, sseNamed("message_start", map[string]any{"type": "message_start", "message": message})...)
		tail, _ := anthropicMessageEvents([][]byte{sseNamed("content_block_start",
			map[string]any{"type": "content_block_start", "index": 0})}, notice)
		out = append(out, tail...)
	}

	if streamed {
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Cache-Control", "no-cache")
	} else {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Content-Length", strconv.Itoa(len(out)))
	}
	w.WriteHeader(http.StatusOK)
	w.Write(out)
	return true
}
