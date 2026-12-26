package detect

import (
	"sort"
	"sync"
	"time"

	"github.com/o7k7/stoplog/transport"
)

// An agent sends its whole conversation with every request. Reading and
// checking all of it each time made a check take as long as the
// conversation was long, until a long one no longer fitted the time a
// check has. A trail is what the detector keeps of a conversation so that
// the next request is read from where this one ended: where each message
// ended and a hash of it (transport.Mark), which tool calls and results
// the messages held, by key, and what was found about them.
//
// Nothing a check decides changes by this. A message is skipped only if
// its bytes are the ones read before, and what was found about its calls
// then is handed back now, so a block still rests on every call in the
// conversation. Findings that depend on the policy are kept only as long
// as the policy stays the same. Counting was once per call before and
// still goes by the call's key, so a message that is read again (because
// the client changed it, or the trail is gone) is not counted again.

const (
	// trailTTL is how long a session's trails are kept after its last
	// request. It is well under sessionTTL on purpose: a trail says "the
	// calls in these messages have been through the checks", which holds
	// only while the checks still remember them.
	trailTTL = sessionTTL / 2
	// maxTrails is how many conversations one session can have trails
	// for. A session is one conversation as a rule; agents that give
	// their sub-agents the parent's session id make it several.
	maxTrails = 4
	// maxTrailMarks and maxTrailItems bound what one trail holds. A
	// conversation that outgrows them is read again from there on with
	// every request.
	maxTrailMarks = 20_000
	maxTrailItems = maxMemoItems
)

// trailBook holds the trails of every session.
type trailBook struct {
	// results says whether tool results are kept track of beside tool
	// calls. Only a Tier2Detector looks at results.
	results bool

	mu       sync.Mutex
	sessions map[string]*trailSession
}

type trailSession struct {
	used time.Time // guarded by the book's mutex

	// mu is held from the moment a request of the session is read until
	// what was found in it is stored, so that a second request of the
	// same conversation never sees messages marked as read whose findings
	// are not there yet. A request that finds it held does not wait: it
	// is read whole, which comes to the same.
	mu      sync.Mutex
	version uint64   // of the policy the findings were made under
	trails  []*trail // most recently used first
}

// trail describes one conversation as the last request carried it.
type trail struct {
	marks []transport.Mark
	// items are the tool calls (and, with results on, tool results) of
	// the conversation in order, and findings what the checks in this
	// package found about its calls. Both say which element they belong
	// to, so that a trail can be cut back to any element.
	items    []trailItem
	findings []trailFinding
	// seen counts the items by the base of their key (see CallKeys).
	seen map[string]int
}

type trailItem struct {
	key          string
	elem, seq    uint32
	idLen, nmLen uint32 // the ID and the tool name are parts of the key
	call         bool
}

type trailFinding struct {
	elem uint32
	f    Finding
}

func newTrailBook(results bool) *trailBook {
	b := &trailBook{results: results, sessions: make(map[string]*trailSession)}
	go b.evictLoop()
	return b
}

func (b *trailBook) evictLoop() {
	ticker := time.NewTicker(evictInterval)
	defer ticker.Stop()
	for range ticker.C {
		b.evict(time.Now().Add(-trailTTL))
	}
}

func (b *trailBook) evict(cutoff time.Time) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for id, s := range b.sessions {
		if s.used.Before(cutoff) {
			delete(b.sessions, id)
		}
	}
}

// session returns the session's entry, a new one if it has none or has
// not been used for trailTTL.
func (b *trailBook) session(id string, now time.Time) *trailSession {
	b.mu.Lock()
	defer b.mu.Unlock()
	s := b.sessions[id]
	if s == nil || now.Sub(s.used) > trailTTL {
		s = &trailSession{}
		b.sessions[id] = s
	}
	s.used = now
	return s
}

// cut shortens the trail to its first n elements.
func (t *trail) cut(n int) {
	if n >= len(t.marks) {
		return
	}
	t.marks = t.marks[:n]

	i := len(t.items)
	for i > 0 && int(t.items[i-1].elem) >= n {
		i--
		base := keyBase(t.items[i].key)
		if t.seen[base]--; t.seen[base] <= 0 {
			delete(t.seen, base)
		}
	}
	clear(t.items[i:])
	t.items = t.items[:i]

	j := len(t.findings)
	for j > 0 && int(t.findings[j-1].elem) >= n {
		j--
	}
	clear(t.findings[j:])
	t.findings = t.findings[:j]
}

// start returns a new trail that holds the first n elements of t. t may
// be nil when n is 0.
func (t *trail) start(n int) *trail {
	c := &trail{seen: make(map[string]int)}
	if n == 0 {
		return c
	}
	c.marks = append(c.marks, t.marks[:n]...)
	for _, it := range t.items {
		if int(it.elem) >= n {
			break
		}
		c.items = append(c.items, it)
		c.seen[keyBase(it.key)]++
	}
	for _, f := range t.findings {
		if int(f.elem) >= n {
			break
		}
		c.findings = append(c.findings, f)
	}
	return c
}

// trailTurn is one request being read along a trail. Exactly one of store
// and drop ends it.
type trailTurn struct {
	book    *trailBook
	s       *trailSession
	t       *trail // cut to what the request kept; the request's own part is added by store
	hist    *transport.History
	kept    int
	added   []transport.Mark
	session string
	now     time.Time

	calls, results []trailItem
	findings       []trailFinding
	ended          bool
}

// begin reads body along the session's trails. It returns nil when the
// body has to be read whole: because it can't be read any other way (see
// transport.ExtractNewHistory), or because another request of the session
// is being read right now. Nothing is held then. Otherwise the session
// stays locked until the turn ends.
func (b *trailBook) begin(session string, version uint64, body []byte, now time.Time) *trailTurn {
	s := b.session(session, now)
	if !s.mu.TryLock() {
		// Waiting would make the requests of a session that carries many
		// conversations at once queue up behind each other.
		return nil
	}
	if s.version != version {
		// The findings kept were made under another policy.
		s.trails, s.version = nil, version
	}

	marks := make([][]transport.Mark, len(s.trails))
	for i, t := range s.trails {
		marks[i] = t.marks
	}
	nh, ok := transport.ExtractNewHistory(body, marks...)
	if !ok {
		s.mu.Unlock()
		return nil
	}

	turn := &trailTurn{book: b, s: s, hist: nh.History, kept: nh.Kept, added: nh.Marks, session: session, now: now}
	var from *trail
	if nh.Trail >= 0 {
		from = s.trails[nh.Trail]
	}
	// A request that goes on where a trail ends, or a little before its
	// end (a retry, a cache marker that moved to a newer message), is the
	// same conversation moving on, and the trail moves with it. One that
	// shares only a start with a trail (a sub-agent given the same system
	// prompt, an edited or summarized history) is another conversation:
	// it gets a trail of its own and the old one stays for whoever still
	// sends that.
	if from != nil && nh.Kept*2 >= len(from.marks) {
		from.cut(nh.Kept)
		turn.t = from
	} else {
		turn.t = from.start(nh.Kept)
	}
	return turn
}

// replayed returns what was found, in earlier requests, about the calls
// in the part of the conversation that was not read again.
func (turn *trailTurn) replayed() []Finding {
	out := make([]Finding, len(turn.t.findings))
	for i, tf := range turn.t.findings {
		out[i] = tf.f
	}
	return out
}

// elem returns the element of the conversation that holds the item
// numbered seq, which is one this request read.
func (turn *trailTurn) elem(seq int) uint32 {
	i := sort.Search(len(turn.added), func(i int) bool { return int(turn.added[i].Items) >= seq })
	return uint32(turn.kept + i)
}

// callKey gives a call that this request read its key (see CallKeys), and
// keeps the call for the trail.
func (turn *trailTurn) callKey(tc transport.ToolCall) string {
	base := callBase(tc)
	key := occurrence(base, turn.t.seen[base])
	turn.t.seen[base]++
	turn.calls = append(turn.calls, trailItem{
		key: key, elem: turn.elem(tc.Seq), seq: uint32(tc.Seq),
		idLen: uint32(len(tc.ID)), nmLen: uint32(len(tc.Name)), call: true,
	})
	return key
}

func (turn *trailTurn) resultKey(r transport.ToolResult) string {
	base := resultBase(r)
	key := occurrence(base, turn.t.seen[base])
	turn.t.seen[base]++
	turn.results = append(turn.results, trailItem{
		key: key, elem: turn.elem(r.Seq), seq: uint32(r.Seq), idLen: uint32(len(r.ID)),
	})
	return key
}

// keep stores what was found about a call this request read, to be handed
// back by replayed when the call is in a later request.
func (turn *trailTurn) keep(tc transport.ToolCall, findings ...[]Finding) {
	elem := turn.elem(tc.Seq)
	for _, fs := range findings {
		for _, f := range fs {
			f.Replayed = true
			turn.findings = append(turn.findings, trailFinding{elem: elem, f: f})
		}
	}
}

// everything returns the whole conversation's results and calls for a
// Tier2Detector: those of the part not read again as known items without
// their text, then the ones this request read, each with its key.
func (turn *trailTurn) everything(results []transport.ToolResult, calls []transport.ToolCall) ([]transport.ToolResult, []transport.ToolCall) {
	for i := range results {
		results[i].Key = turn.resultKey(results[i])
	}
	nc, nr := 0, 0
	for _, it := range turn.t.items {
		if it.call {
			nc++
		} else {
			nr++
		}
	}
	allResults := make([]transport.ToolResult, 0, nr+len(results))
	allCalls := make([]transport.ToolCall, 0, nc+len(calls))
	for _, it := range turn.t.items {
		id := it.key[2 : 2+it.idLen]
		if it.call {
			allCalls = append(allCalls, transport.ToolCall{
				ID: id, Name: it.key[3+it.idLen : 3+it.idLen+it.nmLen],
				Seq: int(it.seq), Key: it.key, Known: true,
				SessionID: turn.session, Timestamp: turn.now,
			})
		} else {
			allResults = append(allResults, transport.ToolResult{ID: id, Seq: int(it.seq), Key: it.key, Known: true})
		}
	}
	return append(allResults, results...), append(allCalls, calls...)
}

// store adds what this request read to the trail and ends the turn.
func (turn *trailTurn) store() {
	if turn.ended {
		return
	}
	turn.ended = true
	t, s := turn.t, turn.s

	t.marks = append(t.marks, turn.added...)
	// Calls and results were collected apart; the trail has them in the
	// order of the conversation.
	ci, ri := 0, 0
	for ci < len(turn.calls) || ri < len(turn.results) {
		if ri == len(turn.results) || (ci < len(turn.calls) && turn.calls[ci].seq < turn.results[ri].seq) {
			t.items = append(t.items, turn.calls[ci])
			ci++
		} else {
			t.items = append(t.items, turn.results[ri])
			ri++
		}
	}
	t.findings = append(t.findings, turn.findings...)

	// Keep the trail within its bounds by cutting it at the last element
	// that fits. What is beyond is read again next time.
	n := min(len(t.marks), maxTrailMarks)
	if len(t.items) > maxTrailItems {
		n = min(n, int(t.items[maxTrailItems].elem))
	}
	t.cut(n)

	// A request without a conversation leaves nothing to go on from, and
	// must not take the place of a trail that does.
	trails := make([]*trail, 0, maxTrails)
	if len(t.marks) > 0 {
		trails = append(trails, t)
	}
	for _, other := range s.trails {
		if other != t && len(trails) < maxTrails {
			trails = append(trails, other)
		}
	}
	s.trails = trails
	s.mu.Unlock()
}

// drop ends a turn that did not get to store: the trail it was working
// on is no longer in step with what was counted, and is forgotten.
func (turn *trailTurn) drop() {
	if turn.ended {
		return
	}
	turn.ended = true
	s := turn.s
	for i, other := range s.trails {
		if other == turn.t {
			s.trails = append(s.trails[:i:i], s.trails[i+1:]...)
			break
		}
	}
	s.mu.Unlock()
}
