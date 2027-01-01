package detect

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/o7k7/stoplog/proxy"
	"github.com/o7k7/stoplog/transport"
)

func refund(args string) transport.ToolCall {
	return transport.ToolCall{Name: "create_refund", Arguments: json.RawMessage(args)}
}

func noRepeatPolicy(raw string, blocks bool) Policy {
	p := DefaultPolicy()
	p.NoRepeat = ParseNoRepeat(raw)
	if blocks {
		p.FailClosedTypes = map[string]struct{}{RepeatedAction: {}}
	}
	return p
}

func TestParseNoRepeat(t *testing.T) {
	got := ParseNoRepeat(" create_refund , @changes;send_email,, ")
	want := map[string]struct{}{"create_refund": {}, "@changes": {}, "send_email": {}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	for _, raw := range []string{"", " , ;", "*", "@"} {
		if got := ParseNoRepeat(raw); got != nil {
			t.Errorf("%q: got %v, want nothing", raw, got)
		}
	}
}

func TestMustNotRepeat(t *testing.T) {
	p := Policy{
		NoRepeat:   ParseNoRepeat("create_refund,@sends"),
		ToolLabels: ParseToolLabels("send_email:sends,private;read_crm:private"),
	}
	for tool, want := range map[string]bool{"create_refund": true, "send_email": true, "read_crm": false, "read_file": false, "@sends": true} {
		if got := p.MustNotRepeat(tool); got != want {
			t.Errorf("%s: got %v, want %v", tool, got, want)
		}
	}
	if (Policy{}).MustNotRepeat("create_refund") {
		t.Error("a policy that names no tool covers one")
	}
}

func TestCountAction(t *testing.T) {
	ct := NewCostTracker()
	p := noRepeatPolicy("create_refund", false)

	if f := ct.CountAction("s", "c:1:create_refund:30#0", true, refund(`{"order":"A-1042","amount":48}`), p); f != nil {
		t.Fatalf("the first refund was flagged: %v", f)
	}
	// What a call limit of one would stop, and this must not.
	if f := ct.CountAction("s", "c:2:create_refund:30#0", true, refund(`{"order":"B-2000","amount":48}`), p); f != nil {
		t.Errorf("a refund for another order was flagged: %v", f)
	}
	if f := ct.CountAction("other", "c:1:create_refund:30#0", true, refund(`{"order":"A-1042","amount":48}`), p); f != nil {
		t.Errorf("sessions share what they remember: %v", f)
	}
	// The same call read again, as happens when a long session's memory of
	// its calls is cleared, is not a repeat of itself.
	if f := ct.CountAction("s", "c:1:create_refund:30#0", true, refund(`{"order":"A-1042","amount":48}`), p); f != nil {
		t.Errorf("a call was taken for a repeat of itself: %v", f)
	}
	// The order of the arguments makes no difference.
	f := ct.CountAction("s", "c:3:create_refund:33#0", true, refund(`{ "amount": 48, "order": "A-1042" }`), p)
	if len(f) != 1 || f[0].Type != RepeatedAction || f[0].Tool != "create_refund" || f[0].SessionID != "s" {
		t.Fatalf("the second refund: got %+v", f)
	}
	if strings.Contains(f[0].Detail, "A-1042") {
		t.Errorf("the detail quotes an argument: %q", f[0].Detail)
	}

	read := transport.ToolCall{Name: "read_file", Arguments: json.RawMessage(`{}`)}
	for i := range 3 {
		if f := ct.CountAction("s", fmt.Sprintf("c:r%d:read_file:2#0", i), true, read, p); f != nil {
			t.Errorf("a tool that is not named was flagged: %v", f)
		}
	}
}

// Long numeric ids that differ only in their last digits are the same
// number as floating point. Taken for the same call, the second of two
// valid refunds would be stopped.
func TestHashAction_KeepsLongNumbersApart(t *testing.T) {
	a := hashAction("create_refund", json.RawMessage(`{"order":1234567890123456781}`))
	b := hashAction("create_refund", json.RawMessage(`{"order":1234567890123456782}`))
	if a == b {
		t.Fatal("two orders, one hash")
	}
	if a != hashAction("create_refund", json.RawMessage(`{ "order" : 1234567890123456781 }`)) {
		t.Error("spaces make a difference")
	}
	// Not JSON, or JSON with something after it, is taken as it is.
	for _, raw := range []string{`{broken`, `{"a":1} {"b":2}`} {
		if got := exactArgs(json.RawMessage(raw)); got != raw {
			t.Errorf("%q became %q", raw, got)
		}
	}
}

func TestRepeatedActions_AsksWithoutRemembering(t *testing.T) {
	ct := NewCostTracker()
	p := noRepeatPolicy("create_refund", true)
	a, b := refund(`{"order":"A"}`), refund(`{"order":"B"}`)

	for range 3 {
		if f := ct.RepeatedActions("s", []transport.ToolCall{a, b}, false, p); f != nil {
			t.Fatalf("asking about a call made it count: %v", f)
		}
	}
	// Twice in one answer is a repeat too.
	if f := ct.RepeatedActions("s", []transport.ToolCall{a, b, a}, false, p); len(f) != 1 {
		t.Errorf("got %d findings for a repeat within one answer, want 1", len(f))
	}
	ct.CountAction("s", "c:1:create_refund:30#0", true, a, p)
	if f := ct.RepeatedActions("s", []transport.ToolCall{b, a}, false, p); len(f) != 1 {
		t.Errorf("got %d findings, want 1", len(f))
	}
	if f := ct.RepeatedActions("s", []transport.ToolCall{a}, false, DefaultPolicy()); f != nil {
		t.Errorf("flagged although the policy names no tool: %v", f)
	}
}

func TestCostTracker_ForgetsActions(t *testing.T) {
	ct := NewCostTracker()
	p := noRepeatPolicy("create_refund", false)
	for i := range maxActions + 5 {
		ct.CountAction("s", fmt.Sprintf("c:%d:create_refund:9#0", i), true, refund(fmt.Sprintf(`{"order":%d}`, i)), p)
	}
	if n := len(ct.actions["s"]); n != maxActions {
		t.Errorf("remembers %d calls, want at most %d", n, maxActions)
	}
	ct.mu.Lock()
	ct.lastSeen["s"] = time.Now().Add(-2 * sessionTTL)
	ct.mu.Unlock()
	ct.evict()
	if _, kept := ct.actions["s"]; kept {
		t.Error("an idle session kept its actions")
	}
}

const refundArgs = `{"order":"A-1042"}`

// refundAnswer sends a request whose history holds a refund for each of
// made, to a provider that answers with a refund for A-1042, and returns
// what the agent gets back.
func refundAnswer(t *testing.T, d *ProxyDetector, onBlock string, stream bool, made ...string) string {
	t.Helper()
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		call := fmt.Sprintf(`[{"index":0,"id":"call_next","type":"function","function":{"name":"create_refund","arguments":%q}}]`, refundArgs)
		if !stream {
			w.Header().Set("Content-Type", "application/json")
			io.WriteString(w, `{"object":"chat.completion","choices":[{"index":0,"finish_reason":"tool_calls","message":{"role":"assistant","content":null,"tool_calls":`+call+`}}]}`)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, `data: {"id":"x","object":"chat.completion.chunk","choices":[{"index":0,"delta":{"role":"assistant","tool_calls":`+call+`}}]}`+"\n\n")
		io.WriteString(w, `data: {"id":"x","object":"chat.completion.chunk","choices":[{"index":0,"delta":{},"finish_reason":"tool_calls"}]}`+"\n\ndata: [DONE]\n\n")
	}))
	defer upstream.Close()
	u, _ := url.Parse(upstream.URL)
	h := proxy.New(proxy.Config{Upstream: u, DetectionTimeout: time.Second, OnBlock: onBlock}, d, nil, d)

	body := conversation(len(made), func(int) string { return "create_refund" }, func(i int) string { return made[i] })
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(string(body)))
	req.Header.Set("X-Stoplog-Session", fmt.Sprintf("s-%v", stream))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec.Body.String()
}

// The point of the check: a refund that failed without saying whether the
// money left is asked for again, and the agent never gets the second call.
func TestNoRepeat_StopsTheRepeatBeforeTheAgentGetsIt(t *testing.T) {
	for _, stream := range []bool{false, true} {
		rep := &captureReporter{}
		d := NewProxyDetector(NewPolicyStore(noRepeatPolicy("create_refund", true)), transport.OpenAI, NewCostTracker(), rep, nil)

		if body := refundAnswer(t, d, proxy.BlockWithError, stream); !strings.Contains(body, `"tool_calls"`) {
			t.Fatalf("stream=%v: the first refund was stopped:\n%s", stream, body)
		}
		for attempt := 1; attempt <= 2; attempt++ {
			body := refundAnswer(t, d, proxy.BlockWithError, stream, refundArgs)
			if !strings.Contains(body, "stoplog_policy_block") || strings.Contains(body, `"tool_calls"`) {
				t.Fatalf("stream=%v: the second refund reached the agent:\n%s", stream, body)
			}
		}
		if n := rep.count(RepeatedAction, "create_refund"); n != 2 {
			t.Errorf("stream=%v: reported %d times for two stopped answers", stream, n)
		}
	}
}

func TestNoRepeat_LetsAnotherOrderThrough(t *testing.T) {
	for _, stream := range []bool{false, true} {
		d := NewProxyDetector(NewPolicyStore(noRepeatPolicy("create_refund", true)), transport.OpenAI, NewCostTracker(), nil, nil)
		if body := refundAnswer(t, d, proxy.BlockWithError, stream, `{"order":"B-2000"}`); !strings.Contains(body, `"tool_calls"`) {
			t.Errorf("stream=%v: a refund for another order was stopped:\n%s", stream, body)
		}
	}
}

// As a message, the block tells the model what to do instead.
func TestNoRepeat_MessageSaysToCheckFirst(t *testing.T) {
	for _, stream := range []bool{false, true} {
		d := NewProxyDetector(NewPolicyStore(noRepeatPolicy("create_refund", true)), transport.OpenAI, NewCostTracker(), nil, nil)
		body := refundAnswer(t, d, proxy.BlockWithMessage, stream, refundArgs)
		if !strings.Contains(body, "[Stoplog]") || !strings.Contains(body, "check whether that call worked") || strings.Contains(body, `"tool_calls"`) {
			t.Errorf("stream=%v: got\n%s", stream, body)
		}
	}
}

// When it only logs, the answer goes through, and the repeat is reported
// once, when the agent has made it, however often the history comes back.
func TestNoRepeat_LoggingOnlyReportsTheRepeatOnce(t *testing.T) {
	rep := &captureReporter{}
	d := NewProxyDetector(NewPolicyStore(noRepeatPolicy("create_refund", false)), transport.OpenAI, NewCostTracker(), rep, nil)

	if body := refundAnswer(t, d, proxy.BlockWithError, false, refundArgs); !strings.Contains(body, `"tool_calls"`) {
		t.Fatalf("the answer was held back although the check only logs:\n%s", body)
	}
	if n := rep.count(RepeatedAction, ""); n != 0 {
		t.Fatalf("reported %d times before the call was made", n)
	}
	for range 3 {
		refundAnswer(t, d, proxy.BlockWithError, false, refundArgs, refundArgs)
	}
	if n := rep.count(RepeatedAction, "create_refund"); n != 1 {
		t.Fatalf("reported %d times, want 1", n)
	}
}

// A conversation of many different calls, sent again on every turn, holds
// no repeat.
func TestNoRepeat_HistoryIsNotARepeat(t *testing.T) {
	for _, reread := range []bool{false, true} {
		rep := &captureReporter{}
		d := NewProxyDetector(NewPolicyStore(noRepeatPolicy("create_refund", true)), transport.OpenAI, NewCostTracker(), rep, nil)
		d.RereadHistory(reread)
		for turn := 1; turn <= 12; turn++ {
			body := conversation(turn, func(int) string { return "create_refund" }, stepArgs)
			if blocked, _, err := d.Detect(context.Background(), sessionRequest("s"), body); blocked {
				t.Fatalf("reread=%v turn %d: blocked: %v", reread, turn, err)
			}
		}
	}
}

func TestNoRepeat_LoadAndRoundTrip(t *testing.T) {
	t.Setenv("NO_REPEAT", "create_refund,@sends")
	p := LoadPolicy()
	raw, err := json.Marshal(p.ToDTO())
	if err != nil {
		t.Fatal(err)
	}
	var dto PolicyDTO
	if err := json.Unmarshal(raw, &dto); err != nil {
		t.Fatal(err)
	}
	want := map[string]struct{}{"create_refund": {}, "@sends": {}}
	if got := dto.ToPolicy().NoRepeat; !reflect.DeepEqual(p.NoRepeat, want) || !reflect.DeepEqual(got, want) {
		t.Fatalf("loaded %v, after a round trip %v, want %v", p.NoRepeat, got, want)
	}
	// A control plane can't switch it on for every tool either.
	if got := (PolicyDTO{NoRepeat: []string{"*", "@", "", "pay"}}).ToPolicy().NoRepeat; len(got) != 1 || !slices.Contains(setToSlice(got), "pay") {
		t.Errorf("got %v, want only pay", got)
	}
	// One that predates the setting refuses fields it doesn't know.
	raw, _ = json.Marshal(DefaultPolicy().ToDTO())
	if strings.Contains(string(raw), "no_repeat") {
		t.Errorf("a policy without the setting mentions it: %s", raw)
	}
}

// However a client writes a call again, it is the same call.
func TestHashAction_SameCallOtherSpelling(t *testing.T) {
	same := [][]string{
		{`{"amount":48.00}`, `{"amount":48}`, `{"amount":48.0}`, `{"amount":4.8e1}`, `{"amount":480E-1}`, `{ "amount" : 0.48e+2 }`},
		{`{"amount":-0.50}`, `{"amount":-0.5}`, `{"amount":-5e-1}`},
		{`{"n":[0,{"z":0.0}]}`, `{"n":[-0,{"z":0e5}]}`},
		{`{"n":4800}`, `{"n":48e2}`},
		{``, ` `, `null`, `{}`, ` { } `},
	}
	hashes := map[string]int{}
	for i, spellings := range same {
		for _, raw := range spellings {
			h := hashAction("t", json.RawMessage(raw))
			if other, seen := hashes[h]; seen && other != i {
				t.Errorf("%s hashes like the calls of group %d", raw, other)
			} else if !seen && raw != spellings[0] {
				t.Errorf("%s does not hash like %s", raw, spellings[0])
			}
			hashes[h] = i
		}
	}
	for _, pair := range [][2]string{{`{"n":48}`, `{"n":480}`}, {`{"n":5}`, `{"n":-5}`}, {`{"n":1e9999999999}`, `{"n":1e9999999998}`}, {`{"n":0.1}`, `{"n":0.01}`}, {`{"n":5}`, `{"n":"5"}`}} {
		if hashAction("t", json.RawMessage(pair[0])) == hashAction("t", json.RawMessage(pair[1])) {
			t.Errorf("%s and %s hash the same", pair[0], pair[1])
		}
	}
}

// One streamed call read in two ways is one call.
func TestRepeatedActions_TwoReadingsOfOneCall(t *testing.T) {
	ct := NewCostTracker()
	p := noRepeatPolicy("create_refund", true)
	reading := func(id, args string) transport.ToolCall {
		return transport.ToolCall{ID: id, Name: "create_refund", Arguments: json.RawMessage(args)}
	}
	one := []transport.ToolCall{reading("c1", `{"order":"A"}`), reading("c1", `{ "order": "A" }`)}
	one[1].Variant = true
	if f := ct.RepeatedActions("s", one, false, p); f != nil {
		t.Errorf("the first refund was flagged: %v", f)
	}
	two := append(one, reading("c2", `{"order":"A"}`))
	if f := ct.RepeatedActions("s", two, false, p); len(f) != 1 {
		t.Errorf("two refunds in one answer: got %d findings, want 1", len(f))
	}
}

func refundHistory(id, args string) []byte {
	return []byte(fmt.Sprintf(`{"model":"m","messages":[{"role":"user","content":"do the task"},{"role":"assistant","content":null,"tool_calls":[{"id":%q,"type":"function","function":{"name":"create_refund","arguments":%q}}]},{"role":"tool","tool_call_id":%q,"content":"Error"}]}`, id, args, id))
}

// stopsNext reports whether a refund with args would be stopped now.
func stopsNext(d *ProxyDetector, args string) bool {
	p := d.policy.Get()
	return len(d.cost.RepeatedActions("s", []transport.ToolCall{{ID: "next", Name: "create_refund", Arguments: json.RawMessage(args)}}, false, p)) == 1
}

func TestNoRepeat_WhatTheHistoryTells(t *testing.T) {
	const a, b = `{"order":"A"}`, `{"order":"B"}`
	detect := func(d *ProxyDetector, body []byte) bool {
		blocked, _, _ := d.Detect(context.Background(), sessionRequest("s"), body)
		return blocked
	}
	newDetector := func(p Policy, rep Reporter) *ProxyDetector {
		return NewProxyDetector(NewPolicyStore(p), transport.OpenAI, NewCostTracker(), rep, nil)
	}
	on := noRepeatPolicy("create_refund", true)

	t.Run("a history written with other spacing holds no repeat", func(t *testing.T) {
		rep := &captureReporter{}
		d := newDetector(on, rep)
		detect(d, refundHistory("c1", `{"order": "A"}`))
		if detect(d, refundHistory("c1", a)) || rep.count(RepeatedAction, "") != 0 {
			t.Error("one refund was taken for two")
		}
	})
	t.Run("a server that starts at call_0 in every answer", func(t *testing.T) {
		d := newDetector(on, nil)
		detect(d, refundHistory("call_0", a))
		detect(d, refundHistory("call_0", b)) // another run in the same session
		if !stopsNext(d, a) || !stopsNext(d, b) {
			t.Error("one of two refunds was not remembered")
		}
	})
	t.Run("switched on in the middle of a conversation", func(t *testing.T) {
		d := newDetector(DefaultPolicy(), nil)
		detect(d, refundHistory("c1", a))
		d.policy.Set(on)
		if detect(d, refundHistory("c1", a)) {
			t.Error("the conversation is refused")
		}
		if !stopsNext(d, a) {
			t.Error("a refund made before the setting is not remembered")
		}
	})
	t.Run("hours of text only", func(t *testing.T) {
		d := newDetector(on, nil)
		detect(d, refundHistory("c1", a))
		d.cost.lastSeen["s"] = time.Now().Add(-2 * sessionTTL)
		detect(d, refundHistory("c1", a)) // nothing new in it
		d.cost.evict()
		if !stopsNext(d, a) {
			t.Error("a session in use forgot its refund")
		}
	})
	t.Run("a repeat that was made is reported and refuses nothing", func(t *testing.T) {
		rep := &captureReporter{}
		d := newDetector(on, rep)
		twice := conversation(2, func(int) string { return "create_refund" }, func(int) string { return a })
		for range 3 {
			if detect(d, twice) {
				t.Fatal("the conversation is refused")
			}
		}
		if n := rep.count(RepeatedAction, "create_refund"); n != 1 {
			t.Errorf("reported %d times, want 1", n)
		}
	})
}

// An agent on the Responses API can leave the conversation with the
// provider: its next request holds the result of a call and not the call.
func TestNoRepeat_ConversationKeptAtTheProvider(t *testing.T) {
	for _, blocks := range []bool{true, false} {
		rep := &captureReporter{}
		d := NewProxyDetector(NewPolicyStore(noRepeatPolicy("create_refund", blocks)), transport.OpenAI, NewCostTracker(), rep, nil)
		n := 0
		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			n++
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprintf(w, `{"id":"resp_%d","object":"response","output":[{"type":"function_call","id":"fc_%d","call_id":"call_%d","name":"create_refund","arguments":"{\"order\":\"A\"}"}]}`, n, n, n)
		}))
		defer upstream.Close()
		u, _ := url.Parse(upstream.URL)
		h := proxy.New(proxy.Config{Upstream: u, DetectionTimeout: time.Second}, d, nil, d)
		ask := func(body string) string {
			req := httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(body))
			req.Header.Set("X-Stoplog-Session", "s")
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			return rec.Body.String()
		}

		if got := ask(`{"model":"m","input":"refund order A"}`); !strings.Contains(got, "create_refund") {
			t.Fatalf("the first refund was stopped: %s", got)
		}
		// The answer got lost on the way and the client asks again: the
		// agent has made no refund yet.
		if got := ask(`{"model":"m","input":"refund order A"}`); !strings.Contains(got, `"function_call"`) {
			t.Fatalf("blocks=%v: a refund nobody made yet was stopped: %s", blocks, got)
		}
		got := ask(`{"model":"m","previous_response_id":"resp_2","input":[{"type":"function_call_output","call_id":"call_2","output":"Error"}]}`)
		if stopped := strings.Contains(got, "stoplog_policy_block"); stopped != blocks {
			t.Fatalf("blocks=%v: the second refund: %s", blocks, got)
		}
		if blocks {
			continue
		}
		ask(`{"model":"m","previous_response_id":"resp_3","input":[{"type":"function_call_output","call_id":"call_3","output":"ok"}]}`)
		if n := rep.count(RepeatedAction, "create_refund"); n != 1 {
			t.Errorf("reported %d times, want 1", n)
		}
	}
}

// The agent parses the arguments and writes other text back than the model
// wrote. What a repeat will look like is the model's text.
func TestNoRepeat_RemembersTheModelsOwnText(t *testing.T) {
	const model, client = `{"order":1234567890123456781}`, `{"order":1234567890123456800}` // JavaScript
	p := noRepeatPolicy("create_refund", true)
	rep := &captureReporter{}
	d := NewProxyDetector(NewPolicyStore(p), transport.OpenAI, NewCostTracker(), rep, nil)
	d.cost.HandOver("s", []transport.ToolCall{{ID: "c1", Name: "create_refund", Arguments: json.RawMessage(model)}}, false, p)
	d.Detect(context.Background(), sessionRequest("s"), refundHistory("c1", client))
	if !stopsNext(d, model) {
		t.Error("the repeat would reach the agent")
	}
	if n := rep.count(RepeatedAction, ""); n != 0 {
		t.Errorf("one refund was reported as %d repeats", n)
	}
}

// A server that starts at call_0 in every answer gives the ID of a call
// that got lost to the next one. Only that one was made.
func TestNoRepeat_LostAnswer(t *testing.T) {
	p := noRepeatPolicy("create_refund", true)
	ct := NewCostTracker()
	lost := transport.ToolCall{ID: "call_0", Name: "create_refund", Arguments: json.RawMessage(`{"order":"A"}`)}
	made := transport.ToolCall{ID: "call_0", Name: "create_refund", Arguments: json.RawMessage(`{"order":"B"}`)}
	ct.HandOver("s", []transport.ToolCall{lost}, false, p)
	ct.HandOver("s", []transport.ToolCall{made}, false, p)
	ct.CountResults("s", []string{"call_0"}, nil, p)
	if f := ct.RepeatedActions("s", []transport.ToolCall{lost}, false, p); f != nil {
		t.Errorf("a refund nobody made would be stopped: %v", f)
	}
	if f := ct.RepeatedActions("s", []transport.ToolCall{made}, false, p); len(f) != 1 {
		t.Error("the refund that was made is not remembered")
	}
}

func TestHandOver_IsBounded(t *testing.T) {
	ct := NewCostTracker()
	p := noRepeatPolicy("create_refund", true)
	for i := range 3 * maxHanded {
		ct.HandOver("s", []transport.ToolCall{{ID: fmt.Sprint(i), Name: "create_refund", Arguments: json.RawMessage(refundArgs)}}, false, p)
	}
	if n := len(ct.handed["s"]); n > maxHanded {
		t.Errorf("%d calls wait for a result, want at most %d", n, maxHanded)
	}
	ct.lastSeen["s"] = time.Now().Add(-2 * sessionTTL)
	ct.evict()
	if _, kept := ct.handed["s"]; kept {
		t.Error("an idle session kept the calls it was given")
	}
}

// A call too large to hold was not compared with the calls before it. That
// says nothing about a tool that may repeat its calls.
func TestNoRepeat_OversizedCall(t *testing.T) {
	for _, c := range []struct {
		noRepeat string
		tools    []string
		want     bool
	}{
		{"send_email", []string{"write_file", "send_email"}, true},
		{"send_email", []string{"write_file"}, false},
		{"send_email", []string{""}, true}, // the name has not arrived
		{"", []string{"send_email", ""}, false},
	} {
		d := NewProxyDetector(NewPolicyStore(noRepeatPolicy(c.noRepeat, true)), transport.OpenAI, NewCostTracker(), nil, nil)
		if block, _ := d.OversizedToolCall(sessionRequest("s"), c.tools, 5<<20); block != c.want {
			t.Errorf("NO_REPEAT=%q, calls to %q: blocked=%v, want %v", c.noRepeat, c.tools, block, c.want)
		}
	}
}
