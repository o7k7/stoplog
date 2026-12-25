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
// about size bytes. No two calls are alike.
func benchConversation(size int) []byte {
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
	body := func() []byte {
		b, _ := json.Marshal(map[string]any{"model": "gpt-test", "stream": true, "messages": messages, "tools": tools})
		return b
	}
	for i, n := 0, len(body()); n < size; i++ {
		id := fmt.Sprintf("call_%d", i)
		pair := []any{
			map[string]any{"role": "assistant", "content": nil, "tool_calls": []any{map[string]any{
				"id": id, "type": "function", "function": map[string]any{"name": "lookup_invoice", "arguments": fmt.Sprintf(`{"id":"%d"}`, 1000+i)},
			}}},
			map[string]any{"role": "tool", "tool_call_id": id, "content": result},
		}
		messages = append(messages, pair...)
		encoded, _ := json.Marshal(pair)
		n += len(encoded)
	}
	return body()
}

// BenchmarkDetect is the request-path check on a conversation that has
// been seen before, which is what all but the first request of a session
// are: the time it takes is time added to every request.
func BenchmarkDetect(b *testing.B) {
	for _, kb := range []int{4, 20, 200, 1000} {
		b.Run(fmt.Sprintf("%dkB", kb), func(b *testing.B) {
			body := benchConversation(kb << 10)
			d := NewProxyDetector(NewPolicyStore(DefaultPolicy()), transport.OpenAI, NewCostTracker(), nil, nil)
			d.WatchToolDefinitions(true)
			req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
			req = req.WithContext(context.WithValue(req.Context(), proxy.CtxSession, "bench"))
			d.Detect(req.Context(), req, body)
			b.SetBytes(int64(len(body)))
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				d.Detect(req.Context(), req, body)
			}
		})
	}
}
