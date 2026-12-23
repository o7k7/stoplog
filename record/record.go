// Package record keeps the record of what an agent did: every tool call
// the model asked for and what became of it, every call to the model with
// its token counts, and every request Stoplog refused. Findings alone say
// what went wrong; this says what happened, including when nothing went
// wrong.
//
// The record is always kept in memory, newest entries only. With a
// directory configured it is also appended to files there, one per day,
// one JSON object per line, and the newest entries are read back from
// them at the start. Each line carries the hash of the line before
// it, so a changed or removed line can be found afterwards (see Verify).
//
// It knows nothing about detection: the detect package builds the entries.
package record

import (
	"sync"
	"sync/atomic"
	"time"
)

// What an entry is about.
const (
	KindToolCall       = "tool_call"       // the model asked for a tool call
	KindModelCall      = "model_call"      // the model answered a request
	KindRequestBlocked = "request_blocked" // Stoplog refused a request to the model
	KindFinding        = "finding"         // something noticed after the fact, about a call or a session
)

// What became of it.
const (
	Allowed = "allowed" // went through, nothing noticed
	Flagged = "flagged" // went through, and a check reported it
	Blocked = "blocked" // stopped: a tool call never reached the agent, a request never reached the model
)

// Where a tool call was seen.
const (
	// SourceAnswer: in the model's answer, before the agent got it.
	SourceAnswer = "answer"
	// SourceHistory: in the conversation an agent sent, for a call that
	// was never seen in an answer (it was made before Stoplog was in the
	// path, or before a restart).
	SourceHistory = "history"
)

// Entry is one line of the record.
type Entry struct {
	// Seq numbers the entries without gaps, across restarts when the
	// record is kept in files.
	Seq  uint64    `json:"seq"`
	Time time.Time `json:"time"`
	Kind string    `json:"kind"`

	Session string `json:"session"`
	Parent  string `json:"parent,omitempty"`
	Role    string `json:"role,omitempty"`
	// User is the end user the agent was working for, as the agent named
	// them (X-Stoplog-User), or a keyed hash of that name when the
	// deployment asked for one. Stoplog can't check it.
	User string `json:"user,omitempty"`

	Tool   string `json:"tool,omitempty"`
	CallID string `json:"call_id,omitempty"`
	Source string `json:"source,omitempty"`
	// Args lists a tool call's arguments by name and size. Their values
	// are left out unless the deployment turned them on, and are masked
	// and cut short when it did.
	Args []Arg `json:"args,omitempty"`

	Decision string    `json:"decision,omitempty"`
	Findings []Finding `json:"findings,omitempty"`

	Model  string  `json:"model,omitempty"`
	Tokens *Tokens `json:"tokens,omitempty"`

	// Prev is the hash of the line before this one in the files. Empty
	// for a record kept in memory only.
	Prev string `json:"prev,omitempty"`
}

// Arg is one argument of a tool call.
type Arg struct {
	Name  string `json:"name"`
	Size  int    `json:"size"` // bytes of its JSON value
	Value string `json:"value,omitempty"`
}

// Finding is what a check reported.
type Finding struct {
	Type     string `json:"type"`
	Severity string `json:"severity"`
	Detail   string `json:"detail,omitempty"`
}

// Tokens are the token counts of one answer.
type Tokens struct {
	Input      int `json:"input"`
	Output     int `json:"output"`
	CacheRead  int `json:"cache_read,omitempty"`
	CacheWrite int `json:"cache_write,omitempty"`
	Total      int `json:"total"`
}

// Config says where the record is kept.
type Config struct {
	// Dir is the directory for the files. Empty keeps the record in
	// memory only.
	Dir string
	// Keep is how many entries stay in memory. Zero means DefaultKeep.
	Keep int
	// RetentionDays deletes files older than this many days. Zero keeps
	// them all.
	RetentionDays int
}

const (
	// DefaultKeep is how many entries are held in memory.
	DefaultKeep = 10_000
	// queueSize bounds what can wait to be written. Past it entries are
	// dropped and counted: recording must never slow a request down.
	queueSize = 4096
)

// Recorder takes entries from the request path and stores them from a
// goroutine of its own.
type Recorder struct {
	queue   chan Entry
	flush   chan chan struct{}
	dropped atomic.Uint64

	mu    sync.RWMutex
	ring  []Entry // the newest entries, as a ring once it is full
	start int     // index of the oldest entry in ring
	seq   uint64
	files *fileLog // nil when the record is kept in memory only
}

// New starts a recorder. It fails only if the directory can't be used.
func New(cfg Config) (*Recorder, error) {
	keep := cfg.Keep
	if keep <= 0 {
		keep = DefaultKeep
	}
	r := &Recorder{
		queue: make(chan Entry, queueSize),
		flush: make(chan chan struct{}),
		ring:  make([]Entry, 0, keep),
	}
	if cfg.Dir != "" {
		files, seq, err := openFileLog(cfg.Dir, cfg.RetentionDays)
		if err != nil {
			return nil, err
		}
		r.files, r.seq = files, seq
		r.ring = append(r.ring, loadNewest(cfg.Dir, keep)...)
	}
	go r.run()
	return r, nil
}

// Add hands an entry over. It never blocks: when more entries are waiting
// than the queue holds, this one is dropped and counted (see Dropped).
func (r *Recorder) Add(e Entry) {
	if e.Time.IsZero() {
		e.Time = time.Now()
	}
	select {
	case r.queue <- e:
	default:
		r.dropped.Add(1)
	}
}

// Dropped is how many entries were lost because they arrived faster than
// they could be stored.
func (r *Recorder) Dropped() uint64 { return r.dropped.Load() }

// Flush returns once every entry added before the call is stored.
func (r *Recorder) Flush() {
	done := make(chan struct{})
	r.flush <- done
	<-done
}

// Entries returns the entries held in memory, oldest first.
func (r *Recorder) Entries() []Entry {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]Entry, 0, len(r.ring))
	out = append(out, r.ring[r.start:]...)
	return append(out, r.ring[:r.start]...)
}

func (r *Recorder) run() {
	for {
		select {
		case e := <-r.queue:
			r.store(e)
		case done := <-r.flush:
			for more := true; more; {
				select {
				case e := <-r.queue:
					r.store(e)
				default:
					more = false
				}
			}
			close(done)
		}
	}
}

func (r *Recorder) store(e Entry) {
	r.mu.Lock()
	defer r.mu.Unlock()

	r.seq++
	e.Seq = r.seq
	if r.files != nil {
		e.Prev = r.files.append(&e)
	}
	if len(r.ring) < cap(r.ring) {
		r.ring = append(r.ring, e)
		return
	}
	r.ring[r.start] = e
	r.start = (r.start + 1) % len(r.ring)
}
