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

// Tier2Incremental is an optional addition to Tier2Detector. Without it,
// a build with a Tier2Detector reads every request whole, because
// CheckRequest is owed the text of the whole conversation every time.
//
// A detector that has it, and answers true, is handed a conversation of
// which only the new part was read. Both lists still hold every tool call
// and result of the conversation, in order, and every item has its Key
// (CallKeys and ResultKeys return those). The items of the part that an
// earlier request of the session carried unchanged are Known: they have
// no Arguments and no Content. Such a detector must:
//
//   - treat a Known item as one it has processed, whatever its own
//     memory says: it was handed to CheckRequest in full by an earlier
//     request. Nothing is to be scanned or counted for it; what was found
//     about it then is to be returned again, marked Replayed, and a check
//     that needs only the tool's name and the policy can run on it;
//   - treat an item that is not Known as before: it may still be one seen
//     in an earlier request (a client that changed an old message makes
//     it be read again), so CallMemo still decides whether it is new.
//
// ctx.Body is the whole request and ctx.UserText the whole conversation's
// text, as always.
type Tier2Incremental interface {
	Tier2Detector
	Incremental() bool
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
