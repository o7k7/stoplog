package detect

import (
	"bytes"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"time"

	"github.com/o7k7/stoplog/record"
)

// CostSink implements the sidecar proxy's Sink interface (structurally —
// see internal/proxy.Sink). It runs after the response stream to the
// client has already finished, so it can afford to parse the captured
// bytes without any latency budget — unlike ProxyDetector, it never blocks
// forwarding by construction.
type CostSink struct {
	cost     *CostTracker
	policy   *PolicyStore
	reporter Reporter
	recorder ActionRecorder
	users    *UserBudget
}

func NewCostSink(cost *CostTracker, policy *PolicyStore, reporter Reporter) *CostSink {
	if reporter == nil {
		reporter = noopReporter{}
	}
	return &CostSink{cost: cost, policy: policy, reporter: reporter, recorder: noRecord{}}
}

func (s *CostSink) Capture(req *http.Request, body []byte) {
	u, ok := extractUsage(body)
	sessionID := sessionIDFromRequest(req)
	// Every answer of the model is one entry in the record, with its
	// token counts when the provider sent them (a stream only does when
	// asked to).
	if ok || isModelCall(req) {
		e := record.Entry{
			Kind:    record.KindModelCall,
			Session: sessionID,
			Parent:  parentSessionIDFromRequest(req),
			Role:    roleFromRequest(req),
			User:    userFromRequest(req),
			Model:   extractModel(body),
		}
		if ok {
			e.Tokens = &record.Tokens{
				Input:      u.PromptTokens + u.InputTokens,
				Output:     u.CompletionTokens + u.OutputTokens,
				CacheRead:  u.CacheReadTokens,
				CacheWrite: u.CacheCreationTokens,
				Total:      u.total(),
			}
		}
		s.recorder.Add(e)
	}
	if !ok {
		return
	}
	findings := s.cost.CheckTokenUsage(sessionID, u.total(), s.policy.Get().TokenBudget)

	// The user's budget for the day. Reaching it is reported once, in the
	// session that got there, and written to the record with the user.
	if user := userFromRequest(req); s.users.Add(user, u.total(), time.Now()) {
		used, _ := s.users.Used(user)
		f := s.users.finding(sessionID, used)
		findings = append(findings, f)
		s.recorder.Add(record.Entry{
			Kind:     record.KindFinding,
			Session:  sessionID,
			Parent:   parentSessionIDFromRequest(req),
			Role:     roleFromRequest(req),
			User:     user,
			Decision: record.Flagged,
			Findings: []record.Finding{{Type: f.Type, Severity: string(f.Severity), Detail: f.Detail}},
		})
	}
	logFindings(findings)
	s.reporter.Report(findings)
}

// LimitUsers makes the sink count every answer's tokens against the end
// user's budget for the day. Give the same budget to the ProxyDetector,
// which is what refuses a user who is over it. Set it before the proxy
// starts serving.
func (s *CostSink) LimitUsers(b *UserBudget) { s.users = b }

// usage unifies the token-count field names of Chat Completions
// (prompt/completion/total), the Responses API (input/output/total) and
// Anthropic Messages (input/output plus the two cache counters, which
// Anthropic reports separately from input_tokens).
type usage struct {
	PromptTokens        int `json:"prompt_tokens"`
	CompletionTokens    int `json:"completion_tokens"`
	TotalTokens         int `json:"total_tokens"`
	InputTokens         int `json:"input_tokens"`
	OutputTokens        int `json:"output_tokens"`
	CacheCreationTokens int `json:"cache_creation_input_tokens"`
	CacheReadTokens     int `json:"cache_read_input_tokens"`
}

func (u usage) total() int {
	if u.TotalTokens > 0 {
		return u.TotalTokens
	}
	return u.PromptTokens + u.CompletionTokens + u.InputTokens + u.OutputTokens +
		u.CacheCreationTokens + u.CacheReadTokens
}

// merge keeps the larger of each counter. A stream reports usage more than
// once (Anthropic: input counts at message_start, the running output count
// in each message_delta), and each report is cumulative for its fields.
func (u usage) merge(o usage) usage {
	return usage{
		PromptTokens:        max(u.PromptTokens, o.PromptTokens),
		CompletionTokens:    max(u.CompletionTokens, o.CompletionTokens),
		TotalTokens:         max(u.TotalTokens, o.TotalTokens),
		InputTokens:         max(u.InputTokens, o.InputTokens),
		OutputTokens:        max(u.OutputTokens, o.OutputTokens),
		CacheCreationTokens: max(u.CacheCreationTokens, o.CacheCreationTokens),
		CacheReadTokens:     max(u.CacheReadTokens, o.CacheReadTokens),
	}
}

var usageKey = []byte(`"usage"`)

// extractUsage finds every "usage": {...} object in the captured bytes and
// merges them. It searches for the key rather than parsing the body as one
// document because the capture is either a JSON response or the tail of an
// SSE stream (several "data: {...}" lines, the first possibly cut), and
// the same search serves both.
//
// Each object is decoded as JSON from where it starts, so it may contain
// nested objects (prompt_tokens_details, cache_creation, ...), which a
// flat pattern match would fail on and count nothing. Text the model wrote
// can't pose as a usage object: inside a JSON string its quotes are
// escaped, so the bare key never appears there.
func extractUsage(body []byte) (usage, bool) {
	var total usage
	found := false
	for rest := body; ; {
		i := bytes.Index(rest, usageKey)
		if i < 0 {
			break
		}
		rest = rest[i+len(usageKey):]

		j := 0
		for j < len(rest) && isJSONSpace(rest[j]) {
			j++
		}
		if j == len(rest) || rest[j] != ':' {
			continue
		}
		j++
		for j < len(rest) && isJSONSpace(rest[j]) {
			j++
		}
		if j == len(rest) || rest[j] != '{' {
			continue // "usage": null, as streams send until the last chunk
		}

		var u usage
		err := json.NewDecoder(bytes.NewReader(rest[j:])).Decode(&u)
		var typeErr *json.UnmarshalTypeError
		if err != nil && !errors.As(err, &typeErr) {
			continue // cut off mid-object
		}
		total = total.merge(u)
		found = true
	}
	return total, found
}

func isJSONSpace(c byte) bool {
	return c == ' ' || c == '\t' || c == '\r' || c == '\n'
}

func logFindings(findings []Finding) {
	if len(findings) == 0 {
		return
	}
	log.Printf("detection finding: %v", &FindingsError{Findings: findings})
}
