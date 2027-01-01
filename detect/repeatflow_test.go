package detect

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/o7k7/stoplog/proxy"
	"github.com/o7k7/stoplog/transport"
)

// refundAgent talks to a provider that answers what it is told, through
// the proxy, with create_refund in NO_REPEAT.
type refundAgent struct {
	t      *testing.T
	h      http.Handler
	d      *ProxyDetector
	rep    *captureReporter
	answer string
	stream bool
}

func newRefundAgent(t *testing.T, blocks bool) *refundAgent {
	a := &refundAgent{t: t, rep: &captureReporter{}}
	a.d = NewProxyDetector(NewPolicyStore(noRepeatPolicy("create_refund", blocks)), transport.OpenAI, NewCostTracker(), a.rep, nil)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if a.stream {
			w.Header().Set("Content-Type", "text/event-stream")
		}
		io.WriteString(w, a.answer)
	}))
	t.Cleanup(upstream.Close)
	u, _ := url.Parse(upstream.URL)
	a.h = proxy.New(proxy.Config{Upstream: u, DetectionTimeout: 5 * time.Second}, a.d, nil, a.d)
	return a
}

// do sends a request that the provider answers with answer, and returns
// what the agent gets.
func (a *refundAgent) do(method, path, body, answer string) string {
	a.answer = answer
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("X-Stoplog-Session", "s")
	rec := httptest.NewRecorder()
	a.h.ServeHTTP(rec, req)
	return rec.Body.String()
}

func (a *refundAgent) want(what string, blocked bool, got string) {
	a.t.Helper()
	if is := strings.Contains(got, "stoplog_policy_block"); is != blocked {
		a.t.Errorf("%s: blocked=%v, want %v: %.300s", what, is, blocked, got)
	}
}

func chatToolCall(id, name, args string) string {
	return fmt.Sprintf(`{"id":%q,"type":"function","function":{"name":%q,"arguments":%q}}`, id, name, args)
}

func chatAnswer(calls ...string) string {
	return `{"object":"chat.completion","choices":[{"index":0,"message":{"role":"assistant","content":null,"tool_calls":[` + strings.Join(calls, ",") + `]}}]}`
}

// chatWith is a request with the calls made so far, each with its result.
func chatWith(calls ...string) string {
	msgs := []string{`{"role":"user","content":"do the task"}`}
	for _, c := range calls {
		var id struct{ ID string }
		json.Unmarshal([]byte(c), &id)
		msgs = append(msgs, `{"role":"assistant","content":null,"tool_calls":[`+c+`]}`, fmt.Sprintf(`{"role":"tool","tool_call_id":%q,"content":"ok"}`, id.ID))
	}
	return `{"model":"m","messages":[` + strings.Join(msgs, ",") + `]}`
}

const (
	chatPath      = "/v1/chat/completions"
	responsesPath = "/v1/responses"
	orderA        = `{"order":"A"}`
)

// Some servers start at call_0 in every answer. A refund that the agent
// was given and did not make must not count once another call_0 is made.
func TestNoRepeat_RefundNeverMade(t *testing.T) {
	refund, read := chatToolCall("call_0", "create_refund", orderA), chatToolCall("call_0", "read_order", orderA)

	a := newRefundAgent(t, true)
	a.do("POST", chatPath, chatWith(), chatAnswer(refund)) // this answer gets lost
	a.do("POST", chatPath, chatWith(), chatAnswer(read))
	a.want("the first refund, after a lost one", false, a.do("POST", chatPath, chatWith(read), chatAnswer(refund)))

	for _, reread := range []bool{false, true} {
		a := newRefundAgent(t, true)
		a.d.RereadHistory(reread)
		a.do("POST", chatPath, chatWith(), chatAnswer(read))
		a.do("POST", chatPath, chatWith(read), chatAnswer(refund)) // lost
		// A new policy has the whole conversation read again.
		p := noRepeatPolicy("create_refund", true)
		p.LoopThreshold = 5
		a.d.policy.Set(p)
		a.want("the same request again", false, a.do("POST", chatPath, chatWith(read), chatAnswer(refund)))
		a.want("the repeat", true, a.do("POST", chatPath, chatWith(read, refund), chatAnswer(refund)))
	}
}

// The same with a conversation the provider keeps: the result of call_0
// says nothing about an earlier call_0 that got lost.
func TestNoRepeat_RefundNeverMade_ConversationAtTheProvider(t *testing.T) {
	answer := func(tool string) string {
		return `{"output":[{"type":"function_call","call_id":"call_0","name":"` + tool + `","arguments":"{\"order\":\"A\"}"}]}`
	}
	const ask = `{"model":"m","input":"refund A"}`
	a := newRefundAgent(t, true)
	a.do("POST", responsesPath, ask, answer("create_refund")) // this answer gets lost
	a.do("POST", responsesPath, ask, answer("read_order"))
	a.want("the first refund", false, a.do("POST", responsesPath,
		`{"model":"m","previous_response_id":"r","input":[{"type":"function_call_output","call_id":"call_0","output":"ok"}]}`, answer("create_refund")))
}

// Two equal calls in one answer: neither has run, and the model is told so.
func TestNoRepeat_TwiceInOneAnswer(t *testing.T) {
	c1, c2 := chatToolCall("c1", "create_refund", orderA), chatToolCall("c2", "create_refund", orderA)
	a := newRefundAgent(t, true)
	for _, calls := range [][]string{{c1, c2}, {c1, c1}, {chatToolCall("", "create_refund", orderA), chatToolCall("", "create_refund", orderA)}} {
		got := a.do("POST", chatPath, chatWith(), chatAnswer(calls...))
		a.want("two refunds in one answer", true, got)
		if !strings.Contains(got, "neither has run") || strings.Contains(got, "already called") {
			t.Errorf("the reason is wrong: %s", got)
		}
	}
	a.want("one refund after that", false, a.do("POST", chatPath, chatWith(), chatAnswer(c1)))

	// With n=2 the answers are alternatives, of which the agent takes one.
	a.want("one refund in each of two choices", false, a.do("POST", chatPath, chatWith(),
		`{"choices":[{"index":0,"message":{"tool_calls":[`+c1+`]}},{"index":1,"message":{"tool_calls":[`+c2+`]}}]}`))
	a.stream = true
	delta := func(choice int, call string) string {
		return fmt.Sprintf("data: {\"choices\":[{\"index\":%d,\"delta\":{\"tool_calls\":[{\"index\":0,%s]}}]}\n\n", choice, call[1:])
	}
	a.want("the same, streamed", false, a.do("POST", chatPath, chatWith(), delta(0, c1)+delta(1, c2)+"data: [DONE]\n\n"))
}

// The events of a stream name one call several times, with whatever ids
// the gateway gives them.
func TestNoRepeat_StreamedResponses(t *testing.T) {
	stream := func(ids string) string {
		item := `{` + ids + `"type":"function_call","name":"create_refund","arguments":"{\"order\":\"A\"}"}`
		return "data: {\"type\":\"response.output_item.added\",\"output_index\":0,\"item\":" + strings.Replace(item, `{\"order\":\"A\"}`, "", 1) + "}\n\n" +
			"data: {\"type\":\"response.function_call_arguments.delta\",\"output_index\":0,\"delta\":\"{\\\"order\\\":\"}\n\n" +
			"data: {\"type\":\"response.function_call_arguments.delta\",\"output_index\":0,\"delta\":\"\\\"A\\\"}\"}\n\n" +
			"data: {\"type\":\"response.output_item.done\",\"output_index\":0,\"item\":" + item + "}\n\n" +
			"data: {\"type\":\"response.completed\",\"response\":{\"output\":[" + item + "]}}\n\n"
	}
	for _, ids := range []string{`"id":"fc_1","call_id":"c1",`, `"call_id":"c1",`, ``} {
		a := newRefundAgent(t, true)
		a.stream = true
		a.want("first refund, ids "+ids, false, a.do("POST", responsesPath, `{"model":"m","stream":true,"input":"refund A"}`, stream(ids)))
		if ids == "" {
			continue // the agent has no id to answer with
		}
		a.want("repeat, ids "+ids, true, a.do("POST", responsesPath,
			`{"model":"m","stream":true,"previous_response_id":"r1","input":[{"type":"function_call_output","call_id":"c1","output":"Error"}]}`, stream(`"id":"fc_2","call_id":"c2",`)))
	}
}

// An answer can be read again, and one made in the background is first
// seen that way.
func TestNoRepeat_StoredAnswer(t *testing.T) {
	answer := func(n int) string {
		return fmt.Sprintf(`{"id":"resp_%d","output":[{"type":"function_call","id":"fc_%d","call_id":"call_%d","name":"create_refund","arguments":"{\"order\":\"A\"}"}]}`, n, n, n)
	}
	const queued = `{"id":"resp","status":"queued","output":[]}`
	result := func(n int) string {
		return fmt.Sprintf(`{"model":"m","background":true,"previous_response_id":"resp_%d","input":[{"type":"function_call_output","call_id":"call_%d","output":"Error %d"}]}`, n, n, n)
	}
	a := newRefundAgent(t, true)
	a.do("POST", responsesPath, `{"model":"m","background":true,"input":"refund A"}`, queued)
	for range 2 {
		a.want("the first refund", false, a.do("GET", responsesPath+"/resp_1", "", answer(1)))
	}
	a.do("POST", responsesPath, result(1), queued)
	a.want("the first answer, read again", false, a.do("GET", responsesPath+"/resp_1", "", answer(1)))
	a.want("the repeat", true, a.do("GET", responsesPath+"/resp_2", "", answer(2)))

	// Reading an old answer again is no new call when its result comes again.
	a.d.policy.Set(noRepeatPolicy("create_refund", false))
	a.do("POST", responsesPath, strings.Replace(result(1), "Error 1", "Error, once more", 1), queued)
	if n := a.rep.count(RepeatedAction, ""); n != 1 { // the one that was blocked
		t.Errorf("%d reports, want 1", n)
	}
}

// Ids that come again with each answer, in a conversation the provider
// keeps: each result is a call that was made.
func TestNoRepeat_SameIDEveryTime(t *testing.T) {
	a := newRefundAgent(t, false)
	answer := `{"output":[{"type":"function_call","call_id":"call_0","name":"create_refund","arguments":"{\"order\":\"A\"}"}]}`
	a.do("POST", responsesPath, `{"model":"m","input":"refund A"}`, answer)
	for _, out := range []string{"Error", "Error again", "ok"} {
		a.do("POST", responsesPath, `{"model":"m","previous_response_id":"r","input":[{"type":"function_call_output","call_id":"call_0","output":"`+out+`"}]}`, answer)
	}
	if n := a.rep.count(RepeatedAction, "create_refund"); n != 2 {
		t.Errorf("%d reports for a call made three times, want 2", n)
	}
}

// A call limit counts a streamed call once, however many ways there are to
// read it.
func TestCallsOverLimit_ReadingsOfOneCall(t *testing.T) {
	p := DefaultPolicy()
	p.CallLimits = ParseCallLimits("send_email:1")
	one := []transport.ToolCall{{Name: "send_email", Arguments: json.RawMessage(`{"a":1}`)}, {Name: "send_email", Arguments: json.RawMessage(`{ "a": 1 }`), Variant: true}}
	ct := NewCostTracker()
	if f := ct.CallsOverLimit("s", one, p); f != nil {
		t.Errorf("the first email is over the limit: %v", f)
	}
	if f := ct.CallsOverLimit("s", append(one, transport.ToolCall{Name: "send_email"}), p); len(f) != 1 {
		t.Errorf("got %d findings for two emails, want 1", len(f))
	}
}

// A custom tool in Chat Completions is checked like a function: by its
// name, by what its input holds, and for being called again.
func TestProxyDetector_ChatCustomTool(t *testing.T) {
	custom := func(id, input string) string {
		return fmt.Sprintf(`{"id":%q,"type":"custom","custom":{"name":"create_refund","input":%q}}`, id, input)
	}
	a := newRefundAgent(t, true)
	p := noRepeatPolicy("create_refund", true)
	p.AllowedTools = map[string]struct{}{"create_refund": {}}
	p.FailClosedTypes["unauthorized_tool"] = struct{}{}
	p.FailClosedTypes["path_traversal"] = struct{}{}
	a.d.policy.Set(p)

	first := custom("c1", "order A")
	a.want("an allowed custom tool", false, a.do("POST", chatPath, chatWith(), chatAnswer(first)))
	a.want("its repeat", true, a.do("POST", chatPath, chatWith(first), chatAnswer(custom("c2", "order A"))))
	a.want("another order", false, a.do("POST", chatPath, chatWith(first), chatAnswer(custom("c2", "order B"))))
	a.want("a path in its input", true, a.do("POST", chatPath, chatWith(first), chatAnswer(custom("c3", "../../etc/passwd"))))
	a.want("a tool not allowed", true, a.do("POST", chatPath, chatWith(first), chatAnswer(strings.Replace(custom("c4", "x"), "create_refund", "drop_db", 1))))
}
