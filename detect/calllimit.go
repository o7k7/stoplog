package detect

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/o7k7/stoplog/transport"
)

// CallLimitExceeded is the finding for a tool call beyond a CallLimit.
const CallLimitExceeded = "call_limit_exceeded"

// AnyTool is the CallLimit target that covers every tool.
const AnyTool = "*"

// A CallLimit caps how many calls one session may make to a tool, to every
// tool with a label, or to tools altogether. The token budget stops a
// session that costs too much; this stops one that does too much: the
// expensive mistake is often the tool call itself (a refund, a bulk email,
// a deploy), and it costs few tokens.
//
// The count is per session and only ever goes up, like the token budget.
type CallLimit struct {
	// Tool is a tool name, or AnyTool. Empty when Label is set.
	Tool string
	// Label is one of the labels in labels.go. Empty when Tool is set.
	Label string
	// Max is how many calls are allowed. The next one is over the limit.
	Max int
}

// Target is the limit's name in CALL_LIMITS and the key it is counted
// under: a tool name, "@label", or "*".
func (l CallLimit) Target() string {
	if l.Label != "" {
		return "@" + l.Label
	}
	return l.Tool
}

// Covers reports whether a call to tool counts toward the limit.
func (l CallLimit) Covers(policy Policy, tool string) bool {
	switch {
	case l.Label != "":
		return policy.HasLabel(tool, l.Label)
	case l.Tool == AnyTool:
		return true
	}
	return l.Tool == tool
}

func (l CallLimit) describe() string {
	switch {
	case l.Label != "":
		return fmt.Sprintf("tools labelled %q", l.Label)
	case l.Tool == AnyTool:
		return "tools"
	}
	return l.Tool
}

func (l CallLimit) finding(tc transport.ToolCall, sessionID string, n int) Finding {
	return Finding{
		Type:      CallLimitExceeded,
		Severity:  SeverityHigh,
		Tool:      tc.Name,
		SessionID: sessionID,
		Detail:    fmt.Sprintf("call %d to %s in this session; the limit is %d", n, l.describe(), l.Max),
	}
}

// ParseCallLimits reads "target:max" entries separated by ";" or ",", the
// form of CALL_LIMITS: "send_email:5;@changes:20;*:200". A target is a
// tool name, "@" and a label, or "*" for every tool. An entry that is
// malformed or allows fewer than one call is skipped; to forbid a tool
// altogether, leave it off TOOL_ALLOWLIST.
func ParseCallLimits(raw string) []CallLimit {
	var limits []CallLimit
	for _, entry := range SplitCallLimits(raw) {
		// The number follows the last colon, so a tool name may have one.
		i := strings.LastIndex(entry, ":")
		if i <= 0 {
			continue
		}
		target := strings.TrimSpace(entry[:i])
		max, err := strconv.Atoi(strings.TrimSpace(entry[i+1:]))
		if err != nil || max < 1 || target == "" || target == "@" {
			continue
		}
		l := CallLimit{Tool: target, Max: max}
		if label, ok := strings.CutPrefix(target, "@"); ok {
			l = CallLimit{Label: label, Max: max}
		}
		limits = append(limits, l)
	}
	return uniqueCallLimits(limits)
}

// SplitCallLimits returns the non-empty entries of a CALL_LIMITS value,
// readable or not.
func SplitCallLimits(raw string) []string {
	var entries []string
	for _, e := range strings.FieldsFunc(raw, func(r rune) bool { return r == ';' || r == ',' }) {
		if e = strings.TrimSpace(e); e != "" {
			entries = append(entries, e)
		}
	}
	return entries
}

// uniqueCallLimits keeps one limit per target, the last one given, so a
// call is never counted twice under the same name.
func uniqueCallLimits(limits []CallLimit) []CallLimit {
	if len(limits) < 2 {
		return limits
	}
	at := make(map[string]int, len(limits))
	out := limits[:0:0]
	for _, l := range limits {
		if i, seen := at[l.Target()]; seen {
			out[i] = l
			continue
		}
		at[l.Target()] = len(out)
		out = append(out, l)
	}
	return out
}

// CountCall counts tc toward every limit that covers it and reports the
// first one it goes over. It must run once per tool call: ProxyDetector
// calls it the first time a call shows up in a session's history.
func (c *CostTracker) CountCall(sessionID string, tc transport.ToolCall, policy Policy) []Finding {
	if len(policy.CallLimits) == 0 {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()

	var findings []Finding
	for _, l := range policy.CallLimits {
		if !l.Covers(policy, tc.Name) {
			continue
		}
		counts := c.calls[sessionID]
		if counts == nil {
			counts = make(map[string]int)
			c.calls[sessionID] = counts
		}
		counts[l.Target()]++
		if n := counts[l.Target()]; n > l.Max && findings == nil {
			findings = []Finding{l.finding(tc, sessionID, n)}
		}
	}
	c.touch(sessionID)
	return findings
}

// CallsOverLimit reports which of calls would go over a limit if the
// session made them now, without counting anything. It is what lets a
// limit stop a call before the agent runs it: the proxy asks about the
// tool calls in a model's answer, and the calls themselves are counted
// later by CountCall, once the agent sends them back as history. A call
// yields at most one finding.
func (c *CostTracker) CallsOverLimit(sessionID string, calls []transport.ToolCall, policy Policy) []Finding {
	if len(policy.CallLimits) == 0 || len(calls) == 0 {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()

	counted := c.calls[sessionID]
	pending := make(map[string]int)
	taken := make(map[string]bool) // the limits the current call counts for
	var findings []Finding
	for _, tc := range calls {
		if !tc.Variant {
			clear(taken)
		}
		over := false
		for _, l := range policy.CallLimits {
			if !l.Covers(policy, tc.Name) {
				continue
			}
			if taken[l.Target()] {
				continue
			}
			taken[l.Target()] = true
			pending[l.Target()]++
			if n := counted[l.Target()] + pending[l.Target()]; n > l.Max && !over {
				findings = append(findings, l.finding(tc, sessionID, n))
				over = true
			}
		}
	}
	return findings
}
