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
	"strings"
	"testing"
	"time"

	"github.com/o7k7/stoplog/proxy"
	"github.com/o7k7/stoplog/transport"
)

func call(name string) transport.ToolCall {
	return transport.ToolCall{Name: name, Arguments: json.RawMessage(`{}`)}
}

func TestParseCallLimits(t *testing.T) {
	got := ParseCallLimits(" send_email:5 ; @changes:20, *:200 ;mcp:crm:delete:1")
	want := []CallLimit{
		{Tool: "send_email", Max: 5},
		{Label: "changes", Max: 20},
		{Tool: AnyTool, Max: 200},
		{Tool: "mcp:crm:delete", Max: 1}, // the number follows the last colon
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v\nwant %+v", got, want)
	}
}

func TestParseCallLimits_SkipsWhatItCannotRead(t *testing.T) {
	for _, raw := range []string{"", " ; , ", "send_email", "send_email:", ":5", "send_email:five", "send_email:0", "send_email:-3", "@:5"} {
		if got := ParseCallLimits(raw); len(got) != 0 {
			t.Errorf("%q: got %+v, want nothing", raw, got)
		}
	}
	if got := ParseCallLimits("broken;send_email:2"); len(got) != 1 || got[0].Tool != "send_email" {
		t.Errorf("a bad entry took a good one with it: %+v", got)
	}
}

// Two limits on the same target would count every call twice.
func TestParseCallLimits_LastOneForATargetWins(t *testing.T) {
	got := ParseCallLimits("send_email:5;@sends:9;send_email:2")
	want := []CallLimit{{Tool: "send_email", Max: 2}, {Label: "sends", Max: 9}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v\nwant %+v", got, want)
	}
}

func TestCountCall_FlagsTheCallAfterTheLimit(t *testing.T) {
	ct := NewCostTracker()
	p := Policy{CallLimits: []CallLimit{{Tool: "send_email", Max: 2}}}

	for i := 1; i <= 2; i++ {
		if f := ct.CountCall("s", call("send_email"), p); f != nil {
			t.Fatalf("call %d of 2 allowed was flagged: %v", i, f)
		}
	}
	f := ct.CountCall("s", call("send_email"), p)
	if len(f) != 1 || f[0].Type != CallLimitExceeded || f[0].Tool != "send_email" || f[0].SessionID != "s" {
		t.Fatalf("third call: got %+v", f)
	}
	if want := "call 3 to send_email in this session; the limit is 2"; f[0].Detail != want {
		t.Errorf("detail %q, want %q", f[0].Detail, want)
	}

	if f := ct.CountCall("s", call("read_file"), p); f != nil {
		t.Errorf("a tool without a limit was flagged: %v", f)
	}
	if f := ct.CountCall("other", call("send_email"), p); f != nil {
		t.Errorf("sessions share a count: %v", f)
	}
}

func TestCountCall_ByLabelAndForEveryTool(t *testing.T) {
	ct := NewCostTracker()
	p := Policy{
		ToolLabels: map[string]map[string]struct{}{
			"write_file": {LabelChanges: {}},
			"delete_row": {LabelChanges: {}},
			"read_file":  {LabelPrivate: {}},
		},
		CallLimits: []CallLimit{{Label: LabelChanges, Max: 2}, {Tool: AnyTool, Max: 5}},
	}

	// Different tools with the label share one count.
	ct.CountCall("s", call("write_file"), p)
	ct.CountCall("s", call("delete_row"), p)
	if f := ct.CountCall("s", call("read_file"), p); f != nil {
		t.Fatalf("a tool without the label was counted toward it: %v", f)
	}
	f := ct.CountCall("s", call("write_file"), p)
	if len(f) != 1 || !strings.Contains(f[0].Detail, `call 3 to tools labelled "changes"`) {
		t.Fatalf("third changing call: got %+v", f)
	}

	// Four calls so far; the sixth of any kind goes over the "*" limit.
	if f := ct.CountCall("s", call("anything"), p); f != nil {
		t.Fatalf("fifth call overall was flagged: %v", f)
	}
	f = ct.CountCall("s", call("anything"), p)
	if len(f) != 1 || !strings.Contains(f[0].Detail, "call 6 to tools in this session; the limit is 5") {
		t.Fatalf("sixth call overall: got %+v", f)
	}
}

// A call over two limits at once is one finding, and counts toward both.
func TestCountCall_OneFindingPerCall(t *testing.T) {
	ct := NewCostTracker()
	p := Policy{CallLimits: []CallLimit{{Tool: "pay", Max: 1}, {Tool: AnyTool, Max: 1}}}
	ct.CountCall("s", call("pay"), p)
	if f := ct.CountCall("s", call("pay"), p); len(f) != 1 {
		t.Fatalf("got %d findings for one call, want 1: %+v", len(f), f)
	}
	if got := ct.calls["s"]; got["pay"] != 2 || got[AnyTool] != 2 {
		t.Errorf("counts %v, want 2 under both targets", got)
	}
}

func TestCallsOverLimit_AsksWithoutCounting(t *testing.T) {
	ct := NewCostTracker()
	p := Policy{CallLimits: []CallLimit{{Tool: "send_email", Max: 3}}}
	ct.CountCall("s", call("send_email"), p)
	ct.CountCall("s", call("send_email"), p)

	one := []transport.ToolCall{call("send_email")}
	for range 5 {
		if f := ct.CallsOverLimit("s", one, p); f != nil {
			t.Fatalf("the third call is within the limit, but asking flagged it: %v", f)
		}
	}
	if n := ct.calls["s"]["send_email"]; n != 2 {
		t.Fatalf("asking changed the count to %d", n)
	}

	// Several calls in one answer are taken together: with two made and
	// three allowed, the second of these is the one over.
	f := ct.CallsOverLimit("s", []transport.ToolCall{call("send_email"), call("read_file"), call("send_email")}, p)
	if len(f) != 1 || !strings.Contains(f[0].Detail, "call 4 to send_email") {
		t.Fatalf("got %+v, want one finding for call 4", f)
	}
	if f := ct.CallsOverLimit("fresh", one, p); f != nil {
		t.Errorf("a session with no calls yet was flagged: %v", f)
	}
}

func TestCostTracker_EvictDropsCallCounts(t *testing.T) {
	ct := NewCostTracker()
	ct.CountCall("s", call("send_email"), Policy{CallLimits: []CallLimit{{Tool: "send_email", Max: 1}}})
	ct.mu.Lock()
	ct.lastSeen["s"] = time.Now().Add(-2 * sessionTTL)
	ct.mu.Unlock()
	ct.evict()
	if _, kept := ct.calls["s"]; kept {
		t.Fatal("an idle session kept its call counts")
	}
}

// An agent sends the whole history again on every turn. Each call still
// counts once, and going over is reported once.
func TestDetect_CallLimitCountsEachCallOnce(t *testing.T) {
	rep := &captureReporter{}
	p := DefaultPolicy()
	p.CallLimits = []CallLimit{{Tool: AnyTool, Max: 3}}
	d := NewProxyDetector(NewPolicyStore(p), transport.OpenAI, NewCostTracker(), rep, nil)

	for turn := 1; turn <= 8; turn++ {
		if blocked, _, _ := d.Detect(context.Background(), sessionRequest("s"), conversation(min(turn, 5), stepName, stepArgs)); blocked {
			t.Fatalf("turn %d: blocked although the limit only logs", turn)
		}
	}
	// Five calls, three allowed: the fourth and fifth are over, once each,
	// however often the history was sent again.
	if n := rep.count(CallLimitExceeded, ""); n != 2 {
		t.Fatalf("reported %d times, want 2", n)
	}
}

func TestDetect_CallLimitBlocksAndStaysBlocked(t *testing.T) {
	p := DefaultPolicy()
	p.CallLimits = []CallLimit{{Tool: "step_2", Max: 1}}
	p.FailClosedTypes = map[string]struct{}{CallLimitExceeded: {}}
	d := NewProxyDetector(NewPolicyStore(p), transport.OpenAI, NewCostTracker(), nil, nil)

	twice := func(i int) string {
		if i >= 2 {
			return "step_2"
		}
		return stepName(i)
	}
	if blocked, _, _ := d.Detect(context.Background(), sessionRequest("s"), conversation(3, twice, stepArgs)); blocked {
		t.Fatal("blocked at the limit, not over it")
	}
	for attempt := 1; attempt <= 2; attempt++ {
		blocked, _, err := d.Detect(context.Background(), sessionRequest("s"), conversation(4, twice, stepArgs))
		if !blocked || err == nil || !strings.Contains(err.Error(), CallLimitExceeded) {
			t.Fatalf("attempt %d: blocked=%v err=%v", attempt, blocked, err)
		}
	}
}

// limitedAnswer sends a request whose history holds made earlier calls to
// send_email, to a provider that answers with one more, and returns what
// the agent gets back.
func limitedAnswer(t *testing.T, d *ProxyDetector, made int, stream bool) string {
	t.Helper()
	plain := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"choices":[{"message":{"role":"assistant","tool_calls":[{"id":"call_1","type":"function","function":{"name":"send_email","arguments":"{}"}}]}}]}`)
	}))
	defer plain.Close()
	upstream := plain
	if stream {
		upstream = streamingUpstream("send_email")
		defer upstream.Close()
	}
	u, _ := url.Parse(upstream.URL)
	h := proxy.New(proxy.Config{Upstream: u, DetectionTimeout: time.Second}, d, nil, d)

	body := conversation(made, func(int) string { return "send_email" }, stepArgs)
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(string(body)))
	req.Header.Set("X-Stoplog-Session", fmt.Sprintf("s-%v", stream))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec.Body.String()
}

// The point of asking before counting: the call that would go over the
// limit is stopped in the model's answer, before the agent can run it.
func TestCallLimit_StopsTheCallBeforeTheAgentGetsIt(t *testing.T) {
	for _, stream := range []bool{false, true} {
		rep := &captureReporter{}
		p := DefaultPolicy()
		p.CallLimits = []CallLimit{{Tool: "send_email", Max: 2}}
		p.FailClosedTypes = map[string]struct{}{CallLimitExceeded: {}}
		d := NewProxyDetector(NewPolicyStore(p), transport.OpenAI, NewCostTracker(), rep, nil)

		if body := limitedAnswer(t, d, 1, stream); strings.Contains(body, "stoplog_policy_block") {
			t.Errorf("stream=%v: the second of two allowed calls was blocked:\n%s", stream, body)
		}
		body := limitedAnswer(t, d, 2, stream)
		if !strings.Contains(body, "stoplog_policy_block") || strings.Contains(body, `"tool_calls"`) {
			t.Errorf("stream=%v: the third call reached the agent:\n%s", stream, body)
		}
		if n := rep.count(CallLimitExceeded, "send_email"); n != 1 {
			t.Errorf("stream=%v: reported %d times, want 1", stream, n)
		}
		// Asking about the answer did not count it: the two calls made are
		// still two.
		if n := d.cost.calls[fmt.Sprintf("s-%v", stream)]["send_email"]; n != 2 {
			t.Errorf("stream=%v: counted %d calls, want 2", stream, n)
		}
	}
}

// A limit that only logs lets the answer through and says nothing yet: the
// call is reported once, when the agent has made it and sends it back.
func TestCallLimit_LoggingOnlyReportsTheCallOnce(t *testing.T) {
	rep := &captureReporter{}
	p := DefaultPolicy()
	p.CallLimits = []CallLimit{{Tool: "send_email", Max: 2}}
	d := NewProxyDetector(NewPolicyStore(p), transport.OpenAI, NewCostTracker(), rep, nil)

	if body := limitedAnswer(t, d, 2, false); !strings.Contains(body, `"tool_calls"`) {
		t.Fatalf("the answer was held back although the limit only logs:\n%s", body)
	}
	if n := rep.count(CallLimitExceeded, ""); n != 0 {
		t.Fatalf("reported %d times before the call was made", n)
	}
	limitedAnswer(t, d, 3, false)
	limitedAnswer(t, d, 3, false)
	if n := rep.count(CallLimitExceeded, "send_email"); n != 1 {
		t.Fatalf("reported %d times, want 1", n)
	}
}

func TestCallLimits_LoadAndRoundTrip(t *testing.T) {
	t.Setenv("CALL_LIMITS", "send_email:5;@changes:20;*:200")
	p := LoadPolicy()

	raw, err := json.Marshal(p.ToDTO())
	if err != nil {
		t.Fatal(err)
	}
	var dto PolicyDTO
	if err := json.Unmarshal(raw, &dto); err != nil {
		t.Fatal(err)
	}
	want := []CallLimit{{Tool: "send_email", Max: 5}, {Label: "changes", Max: 20}, {Tool: AnyTool, Max: 200}}
	for name, got := range map[string][]CallLimit{"environment": p.CallLimits, "after a round trip": dto.ToPolicy().CallLimits} {
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%s: got %+v\nwant %+v", name, got, want)
		}
	}
}

func TestCallLimits_DTOSkipsWhatMakesNoSense(t *testing.T) {
	dto := PolicyDTO{CallLimits: []CallLimitDTO{
		{Tool: "a", Max: 0},                 // allows nothing
		{Max: 3},                            // no target
		{Tool: "a", Label: "sends", Max: 3}, // two targets
		{Tool: "b", Max: 3},
		{Tool: "b", Max: 1}, // same target again: the last one wins
	}}
	want := []CallLimit{{Tool: "b", Max: 1}}
	if got := dto.ToPolicy().CallLimits; !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v\nwant %+v", got, want)
	}
}

// A control plane that predates call limits refuses fields it doesn't
// know, so a policy without limits must not mention them.
func TestCallLimits_LeftOutWhenUnset(t *testing.T) {
	raw, err := json.Marshal(DefaultPolicy().ToDTO())
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "call_limits") {
		t.Fatalf("a policy without limits mentions them: %s", raw)
	}
}
