package detect

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/o7k7/stoplog/proxy"
	"github.com/o7k7/stoplog/transport"
)

// benchConversation is a Chat Completions request in the middle of a task:
// a system prompt, four tools, and a history of tool calls and results of
// about size bytes. No two calls are alike. next is the request of the
// turn after it: the same with one more call and its result.
func benchConversation(size int) (body, next []byte) {
	var tools []any
	for _, name := range []string{"lookup_customer", "lookup_invoice", "search_orders", "send_email"} {
		tools = append(tools, map[string]any{"type": "function", "function": map[string]any{
			"name": name, "description": "Part of the support desk's toolbox.",
			"parameters": map[string]any{"type": "object", "properties": map[string]any{"id": map[string]any{"type": "string"}}},
		}})
	}
	messages := []any{
		map[string]any{"role": "system", "content": "You are the support desk's assistant."},
		map[string]any{"role": "user", "content": "Has invoice 1042 been paid?"},
	}
	result := `{"status":"ok","invoices":[{"number":"1042","amount":"145.00 EUR","paid":"2026-12-18"}],"note":"The customer wrote on 12 December to ask for the invoice again, and it was sent the same day. Nothing is overdue, and the next invoice is due on 1 January."}`
	encode := func() []byte {
		b, _ := json.Marshal(map[string]any{"model": "gpt-test", "stream": true, "messages": messages, "tools": tools})
		return b
	}
	turn := func(i int) int {
		id := fmt.Sprintf("call_%d", i)
		pair := []any{
			map[string]any{"role": "assistant", "content": nil, "tool_calls": []any{map[string]any{
				"id": id, "type": "function", "function": map[string]any{"name": "lookup_invoice", "arguments": fmt.Sprintf(`{"id":"%d"}`, 1000+i)},
			}}},
			map[string]any{"role": "tool", "tool_call_id": id, "content": result},
		}
		messages = append(messages, pair...)
		encoded, _ := json.Marshal(pair)
		return len(encoded)
	}
	i := 0
	for n := len(encode()); n < size; i++ {
		n += turn(i)
	}
	body = encode()
	turn(i)
	return body, encode()
}

// BenchmarkDetect is the request-path check on a conversation that has
// been seen before, which is what all but the first request of a session
// are: the time it takes is time added to every request.
//
// "next turn" is the usual request: the conversation of the request
// before, with one more tool call and its result. "first request" is a
// conversation Stoplog has not seen, which happens once per conversation
// (and again after a restart or a long pause). "whole" is the next turn
// with REREAD_HISTORY on, which is how every request was read up to
// v0.12.0.
func BenchmarkDetect(b *testing.B) {
	for _, mode := range []string{"next turn", "first request", "whole"} {
		for _, kb := range []int{4, 20, 200, 1000} {
			b.Run(fmt.Sprintf("%s/%dkB", mode, kb), func(b *testing.B) {
				body, next := benchConversation(kb << 10)
				d := NewProxyDetector(NewPolicyStore(DefaultPolicy()), transport.OpenAI, NewCostTracker(), nil, nil)
				d.WatchToolDefinitions(true)
				d.RereadHistory(mode == "whole")
				request := func(session string) *http.Request {
					req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
					return req.WithContext(context.WithValue(req.Context(), proxy.CtxSession, session))
				}
				req := request("bench")
				d.Detect(req.Context(), req, next)
				b.SetBytes(int64(len(next)))
				b.ReportAllocs()
				b.ResetTimer()
				for i := 0; i < b.N; i++ {
					if mode == "first request" {
						req = request(fmt.Sprintf("bench-%d", i))
						d.Detect(req.Context(), req, next)
						continue
					}
					// Back to the turn before, off the clock: that takes
					// the last call off the trail, so that the timed
					// request has it to read.
					b.StopTimer()
					d.Detect(req.Context(), req, body)
					b.StartTimer()
					d.Detect(req.Context(), req, next)
				}
			})
		}
	}
}
