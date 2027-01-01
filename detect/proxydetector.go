package detect

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"time"

	"github.com/o7k7/stoplog/proxy"
	"github.com/o7k7/stoplog/record"
	"github.com/o7k7/stoplog/transport"
)

// ProxyDetector adapts Detector to the sidecar proxy's Detector interface
// (satisfied structurally — see internal/proxy.Detector). It extracts tool
// calls and results from the request body and runs tier1 tool-abuse, loop,
// and fan-out checks against Policy directly, plus whatever tier2 (nil-safe
// — see tier2.go) adds on top. Token-budget checks live on CostSink
// instead, since they depend on response usage data rather than the
// request.
type ProxyDetector struct {
	detector *Detector
	cost     *CostTracker
	tier2    Tier2Detector
	memo     *CallMemo
	policy   *PolicyStore
	provider transport.Provider
	reporter Reporter

	// The record of what the agent did (see actionrecord.go). answered
	// remembers which tool calls were recorded from a model's answer, so
	// that seeing them again in the history doesn't record them twice.
	recorder     ActionRecorder
	recordValues bool
	answered     *CallMemo

	// tools notices a changed tool definition (see toolwatch.go). Nil
	// when that check is turned off.
	tools *ToolWatch

	// users is the token budget per end user and day (see userbudget.go).
	// Nil when there is none.
	users *UserBudget

	// trails is what is kept of each conversation so that a request is
	// read from where the one before it ended (see trail.go). Nil when
	// every request is read whole.
	trails *trailBook
}

// tier2 may be nil, in which case the sidecar runs tier1 checks only —
// this is how the open-source build operates; a proprietary build supplies
// the real implementation here instead.
func NewProxyDetector(policy *PolicyStore, provider transport.Provider, cost *CostTracker, reporter Reporter, tier2 Tier2Detector) *ProxyDetector {
	if reporter == nil {
		reporter = noopReporter{}
	}
	p := &ProxyDetector{
		detector: NewDetector(),
		cost:     cost,
		tier2:    tier2,
		memo:     NewCallMemo(),
		policy:   policy,
		provider: provider,
		reporter: reporter,
		recorder: noRecord{},
		answered: NewCallMemo(),
		tools:    NewToolWatch(),
	}
	p.RereadHistory(false)
	return p
}

// RereadHistory says whether every request is read whole. By default only
// what a request adds to its conversation is read and checked, and what
// was found about the rest is kept from the requests before (see
// trail.go); the outcome is the same and the time no longer grows with
// the conversation. With a Tier2Detector that is not a Tier2Incremental,
// every request is read whole whatever is said here. Set it before the
// proxy starts serving.
func (p *ProxyDetector) RereadHistory(on bool) {
	inc, _ := p.tier2.(Tier2Incremental)
	switch {
	case on, p.tier2 != nil && (inc == nil || !inc.Incremental()):
		p.trails = nil
	case p.trails == nil:
		p.trails = newTrailBook(p.tier2 != nil)
	}
}

// LimitUsers makes the detector refuse, when the policy blocks on
// UserTokenBudgetExceeded, the requests of a user who has used b up. Give
// the same budget to the CostSink, which is what counts. Set it before
// the proxy starts serving.
func (p *ProxyDetector) LimitUsers(b *UserBudget) { p.users = b }

// WatchToolDefinitions turns the check for changed tool definitions on or
// off. It is on unless turned off. Set it before the proxy starts serving.
func (p *ProxyDetector) WatchToolDefinitions(on bool) {
	if !on {
		p.tools = nil
	} else if p.tools == nil {
		p.tools = NewToolWatch()
	}
}

func (p *ProxyDetector) Detect(ctx context.Context, req *http.Request, body []byte) (bool, []byte, error) {
	policy, version := p.policy.versioned()
	sessionID := sessionIDFromRequest(req)
	parent := parentSessionIDFromRequest(req)
	role := roleFromRequest(req)

	var findings []Finding

	// CheckTokenUsage only learns a session's usage once its response
	// comes back (see CostSink) — too late to block that request. This
	// catches the case that matters for prevention: a session that's
	// *already* over budget from prior responses gets blocked on its
	// next request, before any further spend.
	if policy.TokenBudget > 0 && p.cost.IsOverBudget(sessionID, policy.TokenBudget) {
		findings = append(findings, Finding{
			Type: "token_budget_exceeded", Severity: SeverityHigh, SessionID: sessionID,
			Detail: "session already over budget from prior responses",
		})
	}

	// The same for a user who has used up the day's tokens, in whatever
	// session they come back. Reaching the budget was reported when it
	// happened (see CostSink), so this is not reported again; it is what a
	// block rests on.
	if used, over := p.users.Used(userFromRequest(req)); over {
		f := p.users.finding(sessionID, used)
		f.Replayed = true
		findings = append(findings, f)
	}

	if parent != "" {
		findings = append(findings, p.cost.CheckFanout(parent, sessionID, policy.MaxFanout)...)
	}

	// Findings that are new with this request and not part of a tool
	// call's own entry in the record: they get an entry each.
	var loose []Finding
	for _, f := range findings {
		if !f.Replayed {
			loose = append(loose, f)
		}
	}

	var rewritten []byte
	if len(body) > 0 {
		now := time.Now()
		p.memo.Touch(sessionID)
		p.answered.Touch(sessionID)
		p.cost.Touch(sessionID)

		// One parse serves tier1 and tier2. As a rule it is a parse of what
		// this request adds to the conversation: the rest was read with
		// the requests before, and what was found then is in the trail.
		// A body that can't be read that way is read whole, and one that
		// isn't JSON yields an empty history, which is the same as
		// nothing to check.
		var hist *transport.History
		var turn *trailTurn
		if p.trails != nil {
			turn = p.trails.begin(sessionID, version, body, now)
		}
		if turn != nil {
			defer turn.drop() // unless it gets to store, below
			hist = turn.hist
			findings = append(findings, turn.replayed()...)
		} else {
			hist, _ = transport.ExtractHistory(body)
		}

		// The tools this request offers to the model, against the
		// definitions seen before.
		changed := p.tools.Check(sessionID, isBlocking(policy, ToolDefinitionChanged), hist.Tools, hist.Functions)
		findings = append(findings, changed...)
		for _, f := range changed {
			if !f.Replayed {
				loose = append(loose, f)
			}
		}

		calls := hist.Calls
		for i := range calls {
			calls[i].SessionID = sessionID
			calls[i].Timestamp = now
		}

		// A conversation comes with all its earlier tool calls, and every
		// one of them counts each time: a block rests on them, whether
		// they are read again or known from the trail. Checks that are
		// pure functions of (call, policy) run on every call that is
		// read; the trail keeps their findings only while the policy
		// stays what it was. Anything that counts runs once per call, the
		// first time it shows up; what it found then is replayed
		// afterwards.
		var keys []string
		if turn == nil {
			keys = CallKeys(calls)
		}
		for i, tc := range calls {
			var key string
			if turn != nil {
				key = turn.callKey(tc)
				calls[i].Key = key
			} else {
				key = keys[i]
			}
			first := p.memo.FirstSight(sessionID, key)

			var pure []Finding
			if f, ok := quarantineFinding(policy, tc); ok {
				pure = append(pure, f)
			}
			pure = append(pure, p.detector.CheckToolAbuse(tc, policy)...)
			if !first {
				for j := range pure {
					pure[j].Replayed = true
				}
			}
			findings = append(findings, pure...)

			repeated := p.cost.CountAction(sessionID, key, first, tc, policy)
			var counted []Finding
			if first {
				counted = p.cost.CheckLoop(sessionID, tc, policy.LoopThreshold)
				counted = append(counted, p.cost.CountCall(sessionID, tc, policy)...)
				counted = append(counted, repeated...)
				p.memo.Remember(sessionID, key, counted)

				// A call recorded from the model's answer has its entry
				// already; what counting found out about it since is
				// added. A call never seen in an answer is recorded here.
				if p.answered.FirstSight(sessionID, recordKey(tc)) {
					all := append(append([]Finding(nil), pure...), counted...)
					p.recorder.Add(p.callEntry(req, sessionID, tc, record.SourceHistory, all, false))
				} else {
					loose = append(loose, counted...)
				}
			} else {
				counted = p.memo.Recall(sessionID, key)
			}
			findings = append(findings, counted...)
			if turn != nil {
				turn.keep(tc, pure, counted)
			}
		}

		// The results say which calls the agent has made, also when it
		// doesn't send the calls.
		answered := p.cost.CountResults(sessionID, hist.ResultIDs(), calls, policy)
		findings = append(findings, answered...)
		loose = append(loose, answered...)

		// A Tier2Detector is handed the whole conversation. Along a trail
		// that is the known calls and results without their text, then
		// the ones just read.
		var results []transport.ToolResult
		if p.tier2 != nil {
			results = hist.Results()
			if turn != nil {
				results, calls = turn.everything(results, calls)
			}
		}
		if turn != nil {
			turn.store()
		}

		// Everything behavioral — injection, escalation, taint, chaining —
		// lives behind Tier2Detector (see tier2.go) and is skipped entirely
		// when nil (the open-source build).
		if p.tier2 != nil {
			tier2Findings, rw := p.tier2.CheckRequest(CheckContext{
				SessionID:       sessionID,
				ParentSessionID: parent,
				Role:            role,
				Policy:          policy,
				Provider:        p.provider,
				Body:            body,
				UserText:        hist.UserText,
			}, results, calls)
			findings = append(findings, tier2Findings...)
			rewritten = rw
			for _, f := range tier2Findings {
				if !f.Replayed {
					loose = append(loose, f)
				}
			}
		}
	}

	// A block rests on every finding, old or new. Only what is new gets
	// reported, and only what is new or blocking is returned for the log
	// and the block message.
	blocked := false
	var fresh, relevant []Finding
	for _, f := range findings {
		blocking := refusesRequest(policy, f)
		if blocking {
			blocked = true
		}
		if !f.Replayed {
			fresh = append(fresh, f)
		}
		if !f.Replayed || blocking {
			relevant = append(relevant, f)
		}
	}

	for _, f := range loose {
		if blocked && refusesRequest(policy, f) {
			continue // it is in the entry for the refused request, below
		}
		e := p.entry(req, sessionID, record.KindFinding, []Finding{f})
		e.Tool = f.Tool
		p.recorder.Add(e)
	}
	if blocked {
		var why []Finding
		for _, f := range findings {
			if refusesRequest(policy, f) {
				why = append(why, f)
			}
		}
		e := p.entry(req, sessionID, record.KindRequestBlocked, why)
		e.Decision = record.Blocked
		p.recorder.Add(e)
	}

	p.reporter.Report(fresh)
	return blocked, rewritten, asError(relevant)
}

// argumentFindingTypes are the built-in findings that come from reading a
// tool call's arguments.
var argumentFindingTypes = []string{"shell_metacharacters", "path_traversal", "suspicious_url"}

// OversizedToolCall implements proxy.OversizeDecider. A streamed tool call
// too large to hold was checked by name only, so it is reported, and it is
// refused when the policy blocks on oversized calls as such
// ("oversized_tool_call" in FailClosedTypes) or on any finding that only
// reading the arguments could have produced: letting it through would
// turn "pad the call" into a way past those. tools are the names of the
// calls held.
func (p *ProxyDetector) OversizedToolCall(req *http.Request, tools []string, held int) (bool, error) {
	policy := p.policy.Get()
	f := Finding{
		Type:      "oversized_tool_call",
		Severity:  SeverityHigh,
		SessionID: sessionIDFromRequest(req),
		Detail:    fmt.Sprintf("streamed tool call exceeded %d bytes before it was complete; its arguments were not checked", held),
	}
	p.reporter.Report([]Finding{f})

	block := isBlocking(policy, f.Type)
	for _, t := range argumentFindingTypes {
		block = block || isBlocking(policy, t)
	}
	for _, ap := range policy.ArgPatterns {
		block = block || isBlocking(policy, ap.Type)
	}
	// Whether a call is a repeat can't be told without its arguments. That
	// matters for the tools that must not repeat one, and for no others.
	if len(policy.NoRepeat) > 0 && isBlocking(policy, RepeatedAction) {
		for _, name := range tools {
			block = block || name == "" || policy.MustNotRepeat(name)
		}
	}
	return block, asError([]Finding{f})
}

// DetectionSkipped implements proxy.SkipObserver: a check ran out of its
// time budget. That is reported, so it is visible beyond the sidecar's
// own log, and the traffic is let through unless the policy lists
// "detection_skipped" in FailClosedTypes, in which case it is refused: a
// deployment can choose to stop what it could not check in time.
func (p *ProxyDetector) DetectionSkipped(req *http.Request, stage string, size int) (bool, error) {
	f := Finding{
		Type:      "detection_skipped",
		Severity:  SeverityMedium,
		SessionID: sessionIDFromRequest(req),
		Detail:    fmt.Sprintf("%s check ran out of its time budget (%d bytes)", stage, size),
	}
	p.reporter.Report([]Finding{f})
	return isBlocking(p.policy.Get(), f.Type), asError([]Finding{f})
}

// Inspect implements proxy.ResponseDetector. See that interface's doc for
// why this exists: it's the one place a tool call can be checked before
// the agent has had any chance to execute it. The proxy calls it with a
// non-streaming response's body, or with a streaming response's tool calls
// assembled into that same shape (proxy/gate.go).
//
// Deliberately scoped to checks that are pure functions of (tc, policy) —
// quarantine enforcement, allowlist, argument scanning — and to what a
// Tier2ResponseDetector can tell without counting anything. Two things are
// deliberately left out:
//
//   - Anything stateful (loop, fan-out, chain tracking, handoff/RecordUse):
//     this same tool call gets checked again via Detect once the agent
//     echoes it back as history, and running a stateful check twice for
//     one logical call would double-count it. Call limits and repeated
//     actions are the two stateful checks that are read here, and only
//     read: when they block, the calls in this answer are compared with
//     what Detect has counted so far, so the call that would go over a
//     limit, or be made twice, never reaches the agent. Counting stays in
//     Detect. When they only log, nothing is reported here; Detect reports
//     the call once it is echoed.
//   - CheckRoleGrant: privilege_escalation is one of the finding types the
//     control plane's shadow-pipeline correlation counts toward
//     quarantine (internal/controlplane/correlation.go). Reporting it from
//     both here and the later Detect call for the same incident would
//     double that count, silently halving the occurrence threshold it was
//     tuned and tested against.
func (p *ProxyDetector) Inspect(ctx context.Context, req *http.Request, body []byte) (bool, []byte, error) {
	policy := p.policy.Get()
	sessionID := sessionIDFromRequest(req)
	// An answer made earlier can be read again (GET /v1/responses/{id}).
	fetched := req.Method == http.MethodGet

	calls, err := transport.ExtractResponseToolCalls(p.provider, body)
	if err != nil || len(calls) == 0 {
		return false, nil, nil
	}

	var findings []Finding
	for _, tc := range calls {
		tc.SessionID = sessionID
		if f, ok := quarantineFinding(policy, tc); ok {
			findings = append(findings, f)
		}
		findings = append(findings, p.detector.CheckToolAbuseStateless(tc, policy)...)
	}
	if isBlocking(policy, CallLimitExceeded) {
		findings = append(findings, p.cost.CallsOverLimit(sessionID, calls, policy)...)
	}
	if isBlocking(policy, RepeatedAction) {
		findings = append(findings, p.cost.RepeatedActions(sessionID, calls, fetched, policy)...)
	}
	if t, ok := p.tier2.(Tier2ResponseDetector); ok {
		findings = append(findings, t.CheckResponse(CheckContext{
			SessionID:       sessionID,
			ParentSessionID: parentSessionIDFromRequest(req),
			Role:            roleFromRequest(req),
			Policy:          policy,
			Provider:        p.provider,
		}, calls)...)
	}

	blocked := false
	for _, f := range findings {
		if isBlocking(policy, f.Type) {
			blocked = true
			break
		}
	}

	if !blocked {
		p.cost.HandOver(sessionID, calls, fetched, policy)
	}

	// Every call in the answer goes into the record, with the findings
	// about its tool. A blocked answer is refused as a whole, so none of
	// its calls reaches the agent.
	for _, tc := range calls {
		var own []Finding
		for _, f := range findings {
			if f.Tool == tc.Name && tc.Name != "" {
				own = append(own, f)
			}
		}
		p.answered.FirstSight(sessionID, recordKey(tc))
		p.recorder.Add(p.callEntry(req, sessionID, tc, record.SourceAnswer, own, blocked))
	}

	p.reporter.Report(findings)
	return blocked, nil, asError(findings)
}

// quarantineFinding reports whether tc.Name has been auto-quarantined by
// the control plane's correlation pass (see internal/controlplane/
// correlation.go) and, if so, the Finding to report for it. Shared between
// Detect and Inspect so the two stay in sync on what quarantine means.
func quarantineFinding(policy Policy, tc transport.ToolCall) (Finding, bool) {
	if _, quarantined := policy.QuarantinedTools[tc.Name]; !quarantined {
		return Finding{}, false
	}
	return Finding{
		Type: "quarantined_tool", Severity: SeverityCritical,
		Tool: tc.Name, SessionID: tc.SessionID,
		Detail: "automatically quarantined after repeated confirmed-bad findings",
	}, true
}

// isBlocking reports whether findingType should refuse the request/response
// outright. quarantined_tool always blocks; everything else is an opt-in
// per Policy.FailClosedTypes (see Phase 0 — fail-open by default).
func isBlocking(policy Policy, findingType string) bool {
	if findingType == "quarantined_tool" {
		return true
	}
	_, ok := policy.FailClosedTypes[findingType]
	return ok
}

// refusesRequest reports whether a finding about a request refuses it. A
// repeated action is the exception to isBlocking: it is stopped in the
// model's answer or not at all (see repeat.go).
func refusesRequest(policy Policy, f Finding) bool {
	return f.Type != RepeatedAction && isBlocking(policy, f.Type)
}

// sessionIDFromRequest returns the session the proxy settled on before
// detection ran: the client's X-Stoplog-Session header, or failing that
// one derived from the conversation itself (proxy.withConversationSession).
// A request that is neither (no header, not a conversation) is bucketed by
// its credential, so it still has something stable to be counted under.
func sessionIDFromRequest(r *http.Request) string {
	// Context first: the director strips the header from the outgoing
	// clone (resp.Request won't have it, but does inherit the context).
	if sid, _ := r.Context().Value(proxy.CtxSession).(string); sid != "" {
		return sid
	}
	if sid := r.Header.Get("X-Stoplog-Session"); sid != "" {
		return sid
	}
	key := proxy.CallerKey(r)
	if key == "" {
		return "anonymous"
	}
	sum := sha256.Sum256([]byte(key))
	return hex.EncodeToString(sum[:8])
}

// parentSessionIDFromRequest reads the parent-session header an agent
// framework can set when spawning a sub-agent, so fan-out can be tracked.
// Absent any such header, there's nothing to attribute fan-out to.
func parentSessionIDFromRequest(r *http.Request) string {
	if s, _ := r.Context().Value(proxy.CtxParentSession).(string); s != "" {
		return s
	}
	return r.Header.Get("X-Stoplog-Parent-Session")
}

// userFromRequest returns the end user a request is made for, as the proxy
// kept it (see proxy.CtxUser): cleaned, and hashed when the deployment
// asked for that. The header itself is not read here, so that neither can
// be skipped.
func userFromRequest(r *http.Request) string {
	u, _ := r.Context().Value(proxy.CtxUser).(string)
	return u
}

// roleFromRequest reads the role an agent framework declares for the agent
// making the request.
func roleFromRequest(r *http.Request) string {
	if s, _ := r.Context().Value(proxy.CtxRole).(string); s != "" {
		return s
	}
	return r.Header.Get("X-Stoplog-Agent-Role")
}
