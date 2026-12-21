package detect

import "github.com/o7k7/stoplog/transport"

// CheckContext carries the per-request identifiers and resolved policy a
// Tier2Detector needs, so it never has to re-derive them from the raw
// request itself.
type CheckContext struct {
	SessionID       string
	ParentSessionID string
	Role            string
	Policy          Policy
	Provider        transport.Provider
	Body            []byte
	// UserText returns what the user wrote in the conversation so far
	// (decoded on first use). May be nil.
	UserText func() string
}

// Tier2Detector is the seam between tier1 (this package, open-source) and
// behavioral detection — indirect prompt injection, privilege escalation,
// chained data-exfiltration, suspicious tool chaining. Those checks are
// deliberately kept out of this package (see structure.md) and reached only
// through this interface. A nil Tier2Detector disables all of it; the
// sidecar then runs tier1-only.
//
// Detect already extracts results/calls from the request body once;
// they're passed in here so a Tier2Detector implementation never has to
// re-parse it. Both lists hold the whole conversation history, not only
// what is new in this request: an implementation that keeps state must
// skip what it has already processed (see CallMemo) and mark what it
// reports about old items as Replayed. The returned rewrittenBody mirrors ProxyDetector.Detect's
// own rewrite return — non-nil only when ctx.Policy.StripInjection caused a
// tool result to be neutralized in place.
type Tier2Detector interface {
	CheckRequest(ctx CheckContext, results []transport.ToolResult, calls []transport.ToolCall) (findings []Finding, rewrittenBody []byte)
}

// Tier2ResponseDetector is an optional addition to Tier2Detector.
// CheckRequest sees a tool call once it is part of the history, which is
// after the agent ran it. A Tier2Detector that also has CheckResponse is
// handed the calls in the model's answer, before the agent gets them, so a
// finding that is set to block stops the call itself.
//
// It may look up what CheckRequest remembered about the session, but must
// not count or record these calls: one that is let through comes back in
// the history and reaches CheckRequest then. ctx has no Body and no
// UserText here.
type Tier2ResponseDetector interface {
	CheckResponse(ctx CheckContext, calls []transport.ToolCall) []Finding
}
