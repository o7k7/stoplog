package detect

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"slices"
	"strconv"
	"strings"

	"github.com/o7k7/stoplog/transport"
)

// RepeatedAction is the finding for a call to a tool in Policy.NoRepeat
// that the session has made before, with the same arguments.
const RepeatedAction = "repeated_action"

// maxActions bounds the calls remembered per session. One past it is not
// remembered, so a repeat of it is let through.
const maxActions = 10_000

// A tool fails without saying whether it did its work, and the model calls
// it again: the customer gets two refunds. Policy.NoRepeat names the tools
// for which that must not happen. A call to one of them is let through
// once per session and set of arguments.
//
// It differs from its two neighbours. A CallLimit counts every call to a
// tool, so a limit of one also stops a refund for another order. The loop
// check looks for the same call too, but only among calls the agent has
// already been given.
//
// It acts on the model's answer only. A repeat that is found in a request
// has reached the agent already (the check ran out of time, or came later
// than the call), and refusing the conversation from then on would undo
// nothing, so it is reported and no more (see refusesRequest).
//
// It can't know whether the first call worked. When it didn't, the repeat
// that would have been right is stopped as well, which is why a tool has
// to be named, and why the finding says to look first. A model that
// changes an argument makes another call, and is not stopped.

// ParseNoRepeat reads a NO_REPEAT value: tool names and "@label" entries
// separated by "," or ";". "*" is left out: an agent reads the same file
// or asks for the same status twice for good reasons.
func ParseNoRepeat(raw string) map[string]struct{} {
	return noRepeatSet(SplitNoRepeat(raw))
}

// SplitNoRepeat returns the non-empty entries of a NO_REPEAT value, usable
// or not.
func SplitNoRepeat(raw string) []string {
	return SplitCallLimits(raw)
}

func noRepeatSet(targets []string) map[string]struct{} {
	var set map[string]struct{}
	for _, t := range targets {
		if t == "" || t == "@" || t == AnyTool {
			continue
		}
		if set == nil {
			set = make(map[string]struct{})
		}
		set[t] = struct{}{}
	}
	return set
}

// MustNotRepeat reports whether NoRepeat covers tool, by its name or by
// one of its labels.
func (p Policy) MustNotRepeat(tool string) bool {
	if len(p.NoRepeat) == 0 {
		return false
	}
	if _, ok := p.NoRepeat[tool]; ok {
		return true
	}
	for target := range p.NoRepeat {
		if label, ok := strings.CutPrefix(target, "@"); ok && p.HasLabel(tool, label) {
			return true
		}
	}
	return false
}

const (
	madeBefore  = "already called with the same arguments in this session; check whether that call worked before making it again"
	twiceAtOnce = "asked for twice in one answer with the same arguments; neither has run, ask for it once"
)

func repeatFinding(tool, sessionID, detail string) Finding {
	return Finding{
		Type:      RepeatedAction,
		Severity:  SeverityHigh,
		Tool:      tool,
		SessionID: sessionID,
		Detail:    detail,
	}
}

// action is the call by which a session first did something.
type action struct {
	id  string // the provider's, may be empty
	key string // see CallKeys; empty when only the call's result was seen
}

// sameCall reports whether a and b are one call, read twice. The key says
// so as a rule. It contains the length of the arguments, so a client that
// writes its history with other spacing changes it; then the ID decides.
// Two calls with one ID and one length are two: some servers start at
// "call_0" in every answer.
func (a action) sameCall(b action) bool {
	if a.key == "" && b.key == "" {
		return false // a result is taken once, see CountResults
	}
	if a.key == b.key {
		return true
	}
	if a.id == "" || a.id != b.id {
		return false
	}
	return a.key == "" || b.key == "" || keyBase(a.key) != keyBase(b.key)
}

// handedCall is a call the agent was given in an answer. Whether the agent
// made it is known once it sends back the call or its result.
type handedCall struct {
	tool   string
	hashes []string // one per reading of a streamed call
}

// maxHanded bounds the calls per session that wait for that.
const maxHanded = 1_000

// CountAction remembers a call from the session's history, and reports it
// if the session had made the same one before. key identifies the call
// (see CallKeys), and first says whether it shows up for the first time:
// one seen before is remembered as well, since the policy may not have
// named its tool then, but is never reported.
//
// An agent that parses the arguments and writes them again can send back
// another text than the model's. A repeat will have the model's text, so
// that is remembered too.
func (c *CostTracker) CountAction(sessionID, key string, first bool, tc transport.ToolCall, policy Policy) []Finding {
	if !policy.MustNotRepeat(tc.Name) {
		return nil
	}
	hash := hashAction(tc.Name, tc.Arguments)
	by := action{id: tc.ID, key: key}

	c.mu.Lock()
	defer c.mu.Unlock()
	c.touch(sessionID)
	repeated := c.didBefore(sessionID, hash, by)
	if !first {
		return nil
	}
	if h, ok := c.handed[sessionID][tc.ID]; ok && h.tool == tc.Name {
		delete(c.handed[sessionID], tc.ID)
		for _, hash := range h.hashes {
			repeated = c.didBefore(sessionID, hash, by) || repeated
		}
	}
	if !repeated {
		return nil
	}
	return []Finding{repeatFinding(tc.Name, sessionID, madeBefore)}
}

// didBefore reports whether another call did what hash stands for, and
// remembers by if none did. Call it locked.
func (c *CostTracker) didBefore(sessionID, hash string, by action) bool {
	made := c.actions[sessionID]
	if earlier, ok := made[hash]; ok {
		return !earlier.sameCall(by)
	}
	if made == nil {
		made = make(map[string]action)
		c.actions[sessionID] = made
	}
	if len(made) < maxActions {
		made[hash] = by
	}
	return false
}

// HandOver notes the calls of an answer that goes to the agent, for
// CountAction and CountResults. fetched is as in RepeatedActions.
func (c *CostTracker) HandOver(sessionID string, calls []transport.ToolCall, fetched bool, policy Policy) {
	if len(policy.NoRepeat) == 0 {
		return
	}
	given := make(map[string]handedCall)
	for _, tc := range calls {
		if tc.ID == "" {
			continue
		}
		h := given[tc.ID]
		if policy.MustNotRepeat(tc.Name) {
			h.tool = tc.Name
			if hash := hashAction(tc.Name, tc.Arguments); !slices.Contains(h.hashes, hash) {
				h.hashes = append(h.hashes, hash)
			}
		}
		given[tc.ID] = h
	}

	c.mu.Lock()
	defer c.mu.Unlock()
	c.touch(sessionID)
	handed := c.handed[sessionID]
	for id, h := range given {
		// A call given out before under this ID, and not made since, was
		// in an answer that got lost. It makes way, whatever the new call
		// is, or the new one's result would count for it.
		delete(handed, id)
		if len(h.hashes) == 0 || fetched && c.madeAs(sessionID, h.hashes, id) {
			continue
		}
		if handed == nil || len(handed) >= maxHanded {
			handed = make(map[string]handedCall)
			c.handed[sessionID] = handed
		}
		handed[id] = h
	}
}

// madeAs reports whether the session did what one of hashes stands for by
// the call with this ID. Call it locked.
func (c *CostTracker) madeAs(sessionID string, hashes []string, id string) bool {
	return slices.ContainsFunc(hashes, func(hash string) bool {
		a, ok := c.actions[sessionID][hash]
		return ok && id != "" && a.id == id
	})
}

// CountResults remembers the calls whose results a request brings without
// the calls themselves, by the ids of the results: an agent that leaves
// the conversation with the provider (previous_response_id) sends no
// calls. inHistory are the calls the same request holds, which were
// CountAction's to count.
//
// A server that gives out the same ids again and again, and also keeps the
// conversation, is not covered in full: two results that are the same to
// the byte are read once.
func (c *CostTracker) CountResults(sessionID string, results []string, inHistory []transport.ToolCall, policy Policy) []Finding {
	c.mu.Lock()
	defer c.mu.Unlock()
	handed := c.handed[sessionID]
	if len(handed) == 0 {
		return nil
	}
	var findings []Finding
	for _, id := range results {
		h, ok := handed[id]
		if !ok || slices.ContainsFunc(inHistory, func(tc transport.ToolCall) bool { return tc.ID == id }) {
			continue
		}
		delete(handed, id)
		repeated := false
		for _, hash := range h.hashes {
			repeated = c.didBefore(sessionID, hash, action{id: id}) || repeated
		}
		if repeated && policy.MustNotRepeat(h.tool) {
			findings = append(findings, repeatFinding(h.tool, sessionID, madeBefore))
		}
	}
	return findings
}

// RepeatedActions reports which of calls the session has made before, or
// are in the answer twice, without remembering anything. Like
// CallsOverLimit it is asked about the calls in a model's answer, so that
// a repeat is stopped before the agent gets it.
//
// fetched marks an answer that the client reads again or asks for later,
// as opposed to one the model has just given. A call in it that was made
// is that call and no repeat.
func (c *CostTracker) RepeatedActions(sessionID string, calls []transport.ToolCall, fetched bool, policy Policy) []Finding {
	type want struct {
		choice int
		hash   string
	}
	var findings []Finding
	var asked map[want]int // which call asks for it
	nth := 0
	for _, tc := range calls {
		if !tc.Variant {
			nth++
		}
		if !policy.MustNotRepeat(tc.Name) {
			continue
		}
		hash := hashAction(tc.Name, tc.Arguments)
		c.mu.Lock()
		_, before := c.actions[sessionID][hash]
		if before && fetched {
			before = !c.madeAs(sessionID, []string{hash}, tc.ID)
		}
		c.mu.Unlock()
		if before {
			findings = append(findings, repeatFinding(tc.Name, sessionID, madeBefore))
			continue
		}
		w := want{tc.Choice, hash}
		if other, twice := asked[w]; twice {
			if other != nth {
				findings = append(findings, repeatFinding(tc.Name, sessionID, twiceAtOnce))
			}
			continue
		}
		if asked == nil {
			asked = make(map[want]int)
		}
		asked[w] = nth
	}
	return findings
}

// hashAction stands for a call to name with args, however it was written:
// key order and spacing make no difference, nor does the way a number is
// spelled (48, 48.0 and 4.8e1). A client that parses the arguments and
// writes them again changes all of these.
//
// It is stricter than the loop check's hashCall, which reads numbers as
// floating point. Two long order numbers that differ in their last digits
// are one and the same there, and here the second refund would be stopped.
func hashAction(name string, args json.RawMessage) string {
	sum := sha256.Sum256([]byte(name + "|" + exactArgs(args)))
	return hex.EncodeToString(sum[:16])
}

func exactArgs(raw json.RawMessage) string {
	// A call without arguments is sent as nothing, null or {}.
	switch trimmed := bytes.TrimSpace(raw); string(trimmed) {
	case "", "null":
		return "{}"
	}
	// Numbers are not read as floating point, where two long ids that
	// differ in their last digits are one and the same.
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v any
	if dec.Decode(&v) != nil {
		return string(raw)
	}
	if _, err := dec.Token(); err != io.EOF {
		return string(raw) // something comes after the value
	}
	b, err := json.Marshal(plainNumbers(v))
	if err != nil {
		return string(raw)
	}
	return string(b)
}

// plainNumbers spells every number in v the same way.
func plainNumbers(v any) any {
	switch v := v.(type) {
	case json.Number:
		return plainNumber(v)
	case map[string]any:
		for k, e := range v {
			v[k] = plainNumbers(e)
		}
	case []any:
		for i, e := range v {
			v[i] = plainNumbers(e)
		}
	}
	return v
}

// maxPlainDigits is how long a whole number can be and still be written
// out by plainNumber.
const maxPlainDigits = 40

// plainNumber writes n one way whatever way it was written: a whole number
// of up to maxPlainDigits digits as such, any other as its digits without
// zeros at either end and a power of ten (0.50 is 5e-1). It is exact, and
// the result stays short however large the exponent.
func plainNumber(n json.Number) json.Number {
	text, negative := strings.CutPrefix(string(n), "-")
	if text != "0" && len(text) <= maxPlainDigits && !strings.ContainsAny(text, ".eE") {
		return n
	}
	exp := 0
	if i := strings.IndexAny(text, "eE"); i >= 0 {
		e, err := strconv.Atoi(text[i+1:])
		if err != nil || e > 1_000_000 || e < -1_000_000 {
			return n
		}
		text, exp = text[:i], e
	}
	whole, fraction, _ := strings.Cut(text, ".")
	digits := strings.TrimLeft(whole+fraction, "0")
	if digits == "" {
		return "0"
	}
	plain := strings.TrimRight(digits, "0")
	exp += len(digits) - len(plain) - len(fraction)
	if exp >= 0 && len(plain)+exp <= maxPlainDigits {
		plain += strings.Repeat("0", exp)
	} else {
		plain += "e" + strconv.Itoa(exp)
	}
	if negative {
		plain = "-" + plain
	}
	return json.Number(plain)
}
