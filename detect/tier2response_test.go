package detect

import (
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

// requestOnly is a Tier2Detector without the optional response check.
type requestOnly struct{}

func (requestOnly) CheckRequest(CheckContext, []transport.ToolResult, []transport.ToolCall) ([]Finding, []byte) {
	return nil, nil
}

// refuseAll also looks at responses, and flags every call in them.
type refuseAll struct {
	requestOnly
	got  CheckContext
	seen []string
}

func (r *refuseAll) CheckResponse(ctx CheckContext, calls []transport.ToolCall) []Finding {
	r.got = ctx
	var out []Finding
	for _, c := range calls {
		r.seen = append(r.seen, c.Name)
		out = append(out, Finding{Type: "refused", Severity: SeverityMedium, Tool: c.Name, SessionID: ctx.SessionID})
	}
	return out
}

func answerThrough(t *testing.T, tier2 Tier2Detector, block, stream bool) string {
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

	p := DefaultPolicy()
	if block {
		p.FailClosedTypes = map[string]struct{}{"refused": {}}
	}
	pd := NewProxyDetector(NewPolicyStore(p), transport.OpenAI, NewCostTracker(), nil, tier2)
	h := proxy.New(proxy.Config{Upstream: u, DetectionTimeout: time.Second}, pd, nil, pd)

	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"messages":[{"role":"user","content":"hi"}]}`))
	req.Header.Set("X-Stoplog-Session", "child")
	req.Header.Set("X-Stoplog-Parent-Session", "parent")
	req.Header.Set("X-Stoplog-Agent-Role", "worker")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec.Body.String()
}

func TestTier2Response_SeesCallsBeforeTheAgent(t *testing.T) {
	for _, stream := range []bool{false, true} {
		r := &refuseAll{}
		if body := answerThrough(t, r, true, stream); strings.Contains(body, `"tool_calls"`) || !strings.Contains(body, "stoplog_policy_block") {
			t.Errorf("stream=%v: the call reached the agent:\n%s", stream, body)
		}
		if strings.Join(r.seen, ",") != "send_email" {
			t.Errorf("stream=%v: saw calls %v", stream, r.seen)
		}
		// The headers are gone from the outgoing request by now.
		if r.got.SessionID != "child" || r.got.ParentSessionID != "parent" || r.got.Role != "worker" {
			t.Errorf("stream=%v: got session %q, parent %q, role %q", stream, r.got.SessionID, r.got.ParentSessionID, r.got.Role)
		}

		if body := answerThrough(t, &refuseAll{}, false, stream); !strings.Contains(body, `"tool_calls"`) {
			t.Errorf("stream=%v: blocked without being asked to:\n%s", stream, body)
		}
	}
}

func TestTier2Response_IsOptional(t *testing.T) {
	for _, tier2 := range []Tier2Detector{nil, requestOnly{}} {
		if body := answerThrough(t, tier2, true, false); !strings.Contains(body, `"tool_calls"`) {
			t.Errorf("%T: the call did not get through:\n%s", tier2, body)
		}
	}
}
