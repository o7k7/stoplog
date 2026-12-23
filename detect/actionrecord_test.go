package detect

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/o7k7/stoplog/proxy"
	"github.com/o7k7/stoplog/record"
	"github.com/o7k7/stoplog/transport"
)

type captureRecorder struct {
	mu  sync.Mutex
	got []record.Entry
}

func (c *captureRecorder) Add(e record.Entry) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.got = append(c.got, e)
}

func (c *captureRecorder) of(kind string) []record.Entry {
	c.mu.Lock()
	defer c.mu.Unlock()
	var out []record.Entry
	for _, e := range c.got {
		if e.Kind == kind {
			out = append(out, e)
		}
	}
	return out
}

// recorded builds a detector and a sink that write to one recorder.
func recorded(p Policy, values bool) (*ProxyDetector, *CostSink, *captureRecorder) {
	rec := &captureRecorder{}
	store, cost := NewPolicyStore(p), NewCostTracker()
	d := NewProxyDetector(store, transport.OpenAI, cost, nil, nil)
	d.RecordTo(rec, values)
	sink := NewCostSink(cost, store, nil)
	sink.RecordTo(rec)
	return d, sink, rec
}

const answerWithCall = `{"model":"gpt-test","choices":[{"message":{"role":"assistant","tool_calls":[{"id":"call_1","type":"function","function":{"name":"send_email","arguments":"{\"to\":\"anna@example.com\",\"body\":\"Hello Anna, your invoice is ready.\"}"}}]}}],"usage":{"prompt_tokens":120,"completion_tokens":30,"total_tokens":150}}`

// through sends one request with the given history through the proxy to a
// provider that answers with a call to send_email.
func through(t *testing.T, d *ProxyDetector, sink *CostSink, history []byte, stream bool) string {
	t.Helper()
	plain := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, answerWithCall)
	}))
	defer plain.Close()
	upstream := plain
	if stream {
		upstream = streamingUpstream("send_email")
		defer upstream.Close()
	}
	u, _ := url.Parse(upstream.URL)
	h := proxy.New(proxy.Config{Upstream: u, DetectionTimeout: time.Second, UserIDKey: userIDKey}, d, sink, d)

	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(string(history)))
	req.Header.Set("X-Stoplog-Session", "s")
	req.Header.Set("X-Stoplog-Agent-Role", "worker")
	req.Header.Set("X-Stoplog-User", "anna@example.com")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec.Body.String()
}

// userIDKey is the proxy's key for hashing user ids in these tests. Empty,
// as in a deployment that didn't set one, unless a test sets it.
var userIDKey string

// Every entry says who the agent was working for, as the agent named
// them, or as a keyed hash when the deployment asked for one.
func TestRecord_EndUser(t *testing.T) {
	d, sink, rec := recorded(DefaultPolicy(), false)
	through(t, d, sink, conversation(0, stepName, stepArgs), false)
	for _, kind := range []string{record.KindToolCall, record.KindModelCall} {
		if got := rec.of(kind); len(got) != 1 || got[0].User != "anna@example.com" {
			t.Errorf("%s: %+v", kind, got)
		}
	}

	userIDKey = "a-secret"
	defer func() { userIDKey = "" }()
	d, sink, rec = recorded(DefaultPolicy(), false)
	through(t, d, sink, conversation(0, stepName, stepArgs), true)
	for _, kind := range []string{record.KindToolCall, record.KindModelCall} {
		got := rec.of(kind)
		if len(got) != 1 || !strings.HasPrefix(got[0].User, "u-") || strings.Contains(got[0].User, "anna") {
			t.Errorf("%s with a key: %+v", kind, got)
		}
	}
	// Argument values are off here, so the address is nowhere in the record.
	raw, _ := json.Marshal(append(rec.of(record.KindToolCall), rec.of(record.KindModelCall)...))
	if strings.Contains(string(raw), "anna@example.com") {
		t.Errorf("the address is in the record: %s", raw)
	}
}

func TestRecord_ToolCallFromAnAnswer(t *testing.T) {
	for _, stream := range []bool{false, true} {
		d, sink, rec := recorded(DefaultPolicy(), false)
		through(t, d, sink, conversation(0, stepName, stepArgs), stream)

		calls := rec.of(record.KindToolCall)
		if len(calls) != 1 {
			t.Fatalf("stream=%v: %d tool calls recorded, want 1: %+v", stream, len(calls), calls)
		}
		e := calls[0]
		if e.Tool != "send_email" || e.CallID != "call_1" || e.Source != record.SourceAnswer || e.Decision != record.Allowed ||
			e.Session != "s" || e.Role != "worker" || len(e.Findings) != 0 {
			t.Errorf("stream=%v: entry %+v", stream, e)
		}
		for _, a := range e.Args {
			if a.Name == "" || a.Size == 0 || a.Value != "" {
				t.Errorf("stream=%v: argument %+v: want a name and a size, and no value", stream, a)
			}
		}
	}
}

// The agent sends the call back with its result. It is in the record
// already and must not be recorded again, however often it comes back.
func TestRecord_CallIsNotRecordedAgainFromTheHistory(t *testing.T) {
	d, sink, rec := recorded(DefaultPolicy(), false)
	through(t, d, sink, conversation(0, stepName, stepArgs), false)

	echoed := []byte(`{"messages":[{"role":"user","content":"do the task"},{"role":"assistant","content":null,"tool_calls":[{"id":"call_1","type":"function","function":{"name":"send_email","arguments":"{\"body\": \"Hello Anna, your invoice is ready.\", \"to\": \"anna@example.com\"}"}}]},{"role":"tool","tool_call_id":"call_1","content":"sent"}]}`)
	for range 3 {
		d.Detect(context.Background(), sessionRequest("s"), echoed)
	}
	if n := len(rec.of(record.KindToolCall)); n != 1 {
		t.Fatalf("%d tool calls recorded, want 1", n)
	}
}

// A call that was never seen in an answer, because it was made before
// Stoplog was in the path, is recorded from the history, once.
func TestRecord_CallOnlyKnownFromTheHistory(t *testing.T) {
	d, _, rec := recorded(DefaultPolicy(), false)
	for turn := 1; turn <= 3; turn++ {
		d.Detect(context.Background(), sessionRequest("s"), conversation(2, stepName, stepArgs))
	}
	calls := rec.of(record.KindToolCall)
	if len(calls) != 2 {
		t.Fatalf("%d tool calls recorded over three requests, want 2", len(calls))
	}
	for i, e := range calls {
		if e.Tool != stepName(i) || e.Source != record.SourceHistory || e.Decision != record.Allowed {
			t.Errorf("entry %d: %+v", i, e)
		}
	}
}

func TestRecord_FlaggedAndBlockedCalls(t *testing.T) {
	p := DefaultPolicy()
	p.AllowedTools = map[string]struct{}{"read_file": {}}

	d, sink, rec := recorded(p, false)
	if body := through(t, d, sink, conversation(0, stepName, stepArgs), false); !strings.Contains(body, `"tool_calls"`) {
		t.Fatalf("the answer was held back although nothing blocks:\n%s", body)
	}
	e := rec.of(record.KindToolCall)[0]
	if e.Decision != record.Flagged || len(e.Findings) != 1 || e.Findings[0].Type != "unauthorized_tool" || e.Findings[0].Severity != "high" {
		t.Errorf("flagged call: %+v", e)
	}

	p.FailClosedTypes = map[string]struct{}{"unauthorized_tool": {}}
	for _, stream := range []bool{false, true} {
		d, sink, rec = recorded(p, false)
		if body := through(t, d, sink, conversation(0, stepName, stepArgs), stream); !strings.Contains(body, "stoplog_policy_block") {
			t.Fatalf("stream=%v: not blocked:\n%s", stream, body)
		}
		e = rec.of(record.KindToolCall)[0]
		if e.Decision != record.Blocked || len(e.Findings) != 1 || e.Findings[0].Type != "unauthorized_tool" {
			t.Errorf("stream=%v: blocked call: %+v", stream, e)
		}
	}
}

// What counting finds out about a call after it ran gets an entry of its
// own, and a refused request gets one each time it is refused.
func TestRecord_LoopFindingsAndRefusedRequests(t *testing.T) {
	same := func(int) string { return "poll" }
	sameArgs := func(int) string { return `{"id":1}` }

	d, _, rec := recorded(DefaultPolicy(), false)
	for turn := 1; turn <= 5; turn++ {
		d.Detect(context.Background(), sessionRequest("s"), conversation(turn, same, sameArgs))
	}
	if n := len(rec.of(record.KindToolCall)); n != 5 {
		t.Errorf("%d tool calls recorded, want 5", n)
	}
	// The fourth and fifth identical calls trip the loop check. They were
	// first seen in the history, so the finding is in their own entry.
	flagged := 0
	for _, e := range rec.of(record.KindToolCall) {
		if e.Decision == record.Flagged && e.Findings[0].Type == "recursive_loop" {
			flagged++
		}
	}
	if flagged != 2 || len(rec.of(record.KindRequestBlocked)) != 0 {
		t.Errorf("%d calls flagged as a loop (want 2), %d refused requests (want 0)", flagged, len(rec.of(record.KindRequestBlocked)))
	}

	p := DefaultPolicy()
	p.FailClosedTypes = map[string]struct{}{"recursive_loop": {}}
	d, _, rec = recorded(p, false)
	for attempt := 1; attempt <= 3; attempt++ {
		if blocked, _, _ := d.Detect(context.Background(), sessionRequest("s"), conversation(4, same, sameArgs)); !blocked {
			t.Fatalf("attempt %d: not blocked", attempt)
		}
	}
	refused := rec.of(record.KindRequestBlocked)
	if len(refused) != 3 {
		t.Fatalf("%d refused requests recorded, want one per attempt (3)", len(refused))
	}
	if e := refused[0]; e.Decision != record.Blocked || len(e.Findings) == 0 || e.Findings[0].Type != "recursive_loop" {
		t.Errorf("refused request: %+v", e)
	}
}

// A finding about a call that was recorded from the model's answer can't
// go into that entry any more, so it gets one of its own.
func TestRecord_LateFindingAboutAnAnsweredCall(t *testing.T) {
	p := DefaultPolicy()
	p.CallLimits = []CallLimit{{Tool: "send_email", Max: 1}}
	d, sink, rec := recorded(p, false)

	// Two answers, each asking for send_email, and the agent makes both
	// calls. The provider here numbers its calls from 1 in every answer,
	// as some do, so both come back with the same id.
	sent := func(n int) []byte {
		turn := `,{"role":"assistant","content":null,"tool_calls":[{"id":"call_1","type":"function","function":{"name":"send_email","arguments":"{}"}}]},{"role":"tool","tool_call_id":"call_1","content":"sent"}`
		return []byte(`{"messages":[{"role":"user","content":"do the task"}` + strings.Repeat(turn, n) + `]}`)
	}
	through(t, d, sink, sent(0), false)
	through(t, d, sink, sent(1), false)
	d.Detect(context.Background(), sessionRequest("s"), sent(2))

	if n := len(rec.of(record.KindToolCall)); n != 2 {
		t.Fatalf("%d tool calls recorded, want 2", n)
	}

	late := rec.of(record.KindFinding)
	if len(late) != 1 || late[0].Tool != "send_email" || late[0].Findings[0].Type != CallLimitExceeded || late[0].Decision != record.Flagged {
		t.Fatalf("late findings: %+v", late)
	}
}

func TestRecord_ArgumentValuesOnlyWhenTurnedOn(t *testing.T) {
	d, sink, rec := recorded(DefaultPolicy(), true)
	through(t, d, sink, conversation(0, stepName, stepArgs), false)

	args := rec.of(record.KindToolCall)[0].Args
	if len(args) != 2 || args[0].Name != "body" || args[1].Name != "to" {
		t.Fatalf("arguments: %+v", args)
	}
	if !strings.Contains(args[0].Value, "Hello Anna") {
		t.Errorf("value of body: %q", args[0].Value)
	}
	// An email address is masked the way a finding's detail is.
	if strings.Contains(args[1].Value, "anna@example.com") || !strings.Contains(args[1].Value, "@example.com") {
		t.Errorf("value of to is not masked: %q", args[1].Value)
	}
}

func TestDescribeArgs(t *testing.T) {
	if got := describeArgs(nil, true); got != nil {
		t.Errorf("no arguments: %+v", got)
	}
	// Not an object: one item without a name.
	if got := describeArgs(json.RawMessage(`"just text"`), false); len(got) != 1 || got[0].Name != "" || got[0].Size != 11 {
		t.Errorf("a string: %+v", got)
	}
	// Too large to take apart in time: one item, and a value cut short.
	big := json.RawMessage(`{"content":"` + strings.Repeat("é", maxDescribedArgs) + `"}`)
	got := describeArgs(big, true)
	if len(got) != 1 || got[0].Size != len(big) || len(got[0].Value) > maxRecordedValue+3 || !strings.HasSuffix(got[0].Value, "...") {
		t.Errorf("large arguments: %d items, size %d, value of %d bytes", len(got), got[0].Size, len(got[0].Value))
	}
	if !json.Valid([]byte(fmt.Sprintf("%q", got[0].Value))) || strings.ContainsRune(got[0].Value, '\uFFFD') {
		t.Errorf("the value was cut in the middle of a character: %q", got[0].Value[len(got[0].Value)-8:])
	}
}

func TestRecord_ModelCallWithTokens(t *testing.T) {
	d, sink, rec := recorded(DefaultPolicy(), false)
	through(t, d, sink, conversation(0, stepName, stepArgs), false)

	calls := rec.of(record.KindModelCall)
	if len(calls) != 1 {
		t.Fatalf("%d model calls recorded, want 1", len(calls))
	}
	e := calls[0]
	if e.Model != "gpt-test" || e.Session != "s" || e.Tokens == nil || e.Tokens.Input != 120 || e.Tokens.Output != 30 || e.Tokens.Total != 150 {
		t.Errorf("model call: %+v tokens %+v", e, e.Tokens)
	}

	// A stream without token counts is still a call to the model.
	d, sink, rec = recorded(DefaultPolicy(), false)
	through(t, d, sink, conversation(0, stepName, stepArgs), true)
	if calls := rec.of(record.KindModelCall); len(calls) != 1 || calls[0].Tokens != nil {
		t.Errorf("streamed model call: %+v", calls)
	}

	// Listing models is not.
	sink.Capture(httptest.NewRequest(http.MethodGet, "/v1/models", nil), []byte(`{"data":[{"id":"gpt-test"}]}`))
	if n := len(rec.of(record.KindModelCall)); n != 1 {
		t.Errorf("a GET was recorded as a model call (%d)", n)
	}
}

func TestExtractModel(t *testing.T) {
	for body, want := range map[string]string{
		`{"id":"x","model":"gpt-test","choices":[]}`:                                 "gpt-test",
		`{"model" : "claude-x"}`:                                                     "claude-x",
		"data: {\"choices\":[],\"model\":\"m-stream\"}\n\ndata: [DONE]\n\n":          "m-stream",
		`{"choices":[{"message":{"content":"the \"model\": \"fake\" is in text"}}]}`: "",
		`{"model":null,"x":{"model":"second"}}`:                                      "second",
		`{}`:                                                                         "",
	} {
		if got := extractModel([]byte(body)); got != want {
			t.Errorf("%s: got %q, want %q", body, got, want)
		}
	}
}
