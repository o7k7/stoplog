package detect

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"hash/maphash"
	"sync"
	"time"

	"github.com/o7k7/stoplog/transport"
)

// ToolDefinitionChanged is the finding for a tool that a request offers to
// the model under a name Stoplog knows, with a description or parameters
// it has not seen for that name.
const ToolDefinitionChanged = "tool_definition_changed"

const (
	// maxWatchedTools bounds the tool names remembered. A name past it is
	// not followed.
	maxWatchedTools = 10_000
	// maxDefinitions is how many different definitions of one tool are
	// remembered. A tool that reaches it has a definition that changes all
	// the time (a date or a user's name written into its description), and
	// is no longer reported.
	maxDefinitions = 8
	// maxSeenLists bounds the tool lists recognized by their bytes alone.
	maxSeenLists = 4096
	// maxToolListBytes is the size up to which a request's tool list is
	// taken apart. Taking apart a new list costs time in the request path,
	// about 3 ms for 400 kB, and a larger one is left alone.
	maxToolListBytes = 1 << 20
)

// ToolWatch notices when a tool's definition changes.
//
// Every request carries the tools it offers to the model: their names,
// what the model is told each one does, and their parameters. The agent's
// author approved those once. When a tool server is updated, or an
// unpinned package pulls a new version, the description the model reads
// can change without anyone looking at it again, and a description is an
// instruction to the model. ToolWatch remembers each definition it has
// seen and reports a new one under a known name.
//
// It goes by what it sees first: the first definition of a name is taken
// as given, since there is nothing to compare it to, and so is a tool
// that is new altogether (the allowlist decides whether it may be
// called). What it knows is kept in memory, for every session of this
// process together, so a change between two runs of an agent is noticed
// as long as Stoplog kept running, and one made while Stoplog was down is
// not. It sees the definition a request states, never what the tool does.
//
// A finding names the tool and which part changed. It never quotes a
// description: a changed description may be an attack on the model, and a
// finding's detail can end up in front of the model (ON_BLOCK=message).
type ToolWatch struct {
	mu   sync.Mutex
	seed maphash.Seed
	// lists are the tool lists already gone through, by a hash of their
	// bytes, so that the usual request, which repeats the list of the one
	// before, costs one hash and nothing else.
	lists map[uint64]struct{}
	tools map[string]*watchedTool
	// refused are the definitions already reported while they were being
	// blocked, so that each is reported once and refused every time.
	refused map[definitionPrint]struct{}
}

type watchedTool struct {
	firstSeen time.Time
	known     []definitionPrint
	quiet     bool // changes too often to follow
}

// definitionPrint identifies one definition: its description and the rest
// of it, hashed apart so that a finding can say which changed.
type definitionPrint struct {
	description, rest [sha256.Size]byte
}

func NewToolWatch() *ToolWatch {
	return &ToolWatch{
		seed:    maphash.MakeSeed(),
		lists:   map[uint64]struct{}{},
		tools:   map[string]*watchedTool{},
		refused: map[definitionPrint]struct{}{},
	}
}

// Check goes through the tools a request offers (the raw "tools" and
// "functions" values of its body) and returns a finding for each known
// tool whose definition is new.
//
// Without pin, a new definition is reported once and known from then on.
// With pin, which is how a policy that blocks on the finding calls it, a
// new definition is never taken in: it is reported once and found again on
// every request that carries it, so that the block holds until Stoplog is
// restarted. What Stoplog saw first stays the definition that counts.
func (w *ToolWatch) Check(sessionID string, pin bool, tools, functions json.RawMessage) []Finding {
	if w == nil || len(tools)+len(functions) == 0 || len(tools)+len(functions) > maxToolListBytes {
		return nil
	}
	var h maphash.Hash
	h.SetSeed(w.seed)
	h.Write(tools)
	h.WriteByte(0)
	h.Write(functions)
	list := h.Sum64()

	w.mu.Lock()
	_, seen := w.lists[list]
	w.mu.Unlock()
	if seen {
		return nil
	}

	// A list not seen before is taken apart outside the lock, so that
	// other requests don't wait for it.
	defs := transport.ExtractToolDefinitions(tools, functions)
	prints := make([]definitionPrint, len(defs))
	for i, def := range defs {
		prints[i] = definitionPrint{sha256.Sum256([]byte(def.Description)), sha256.Sum256(def.Rest)}
	}

	w.mu.Lock()
	defer w.mu.Unlock()
	var findings []Finding
	now := time.Now()
	for i, def := range defs {
		fp := prints[i]
		tool := w.tools[def.Name]
		if tool == nil {
			if len(w.tools) < maxWatchedTools {
				w.tools[def.Name] = &watchedTool{firstSeen: now, known: []definitionPrint{fp}}
			}
			continue
		}
		if tool.quiet || tool.knows(fp) {
			continue
		}

		f := Finding{
			Type: ToolDefinitionChanged, Severity: SeverityMedium, Tool: def.Name, SessionID: sessionID,
			Detail: fmt.Sprintf("%s changed since Stoplog first saw this tool %s, new definition %s",
				tool.differsIn(fp), ago(now.Sub(tool.firstSeen)), fp.short()),
		}
		if pin {
			if _, again := w.refused[fp]; again {
				f.Replayed = true
			} else if len(w.refused) < maxWatchedTools {
				w.refused[fp] = struct{}{}
			}
			findings = append(findings, f)
			continue
		}
		tool.known = append(tool.known, fp)
		if len(tool.known) >= maxDefinitions {
			tool.quiet = true
			f.Detail += fmt.Sprintf("; it has had %d definitions and is no longer reported", len(tool.known))
		}
		findings = append(findings, f)
	}

	// A list with a definition that is being refused is gone through
	// again next time, so that it is refused again.
	if !pin || len(findings) == 0 {
		if len(w.lists) >= maxSeenLists {
			clear(w.lists)
		}
		w.lists[list] = struct{}{}
	}
	return findings
}

func (t *watchedTool) knows(p definitionPrint) bool {
	for _, k := range t.known {
		if k == p {
			return true
		}
	}
	return false
}

// differsIn says which part of a definition is new, compared to the
// definitions known: "its description", "its parameters", or both.
func (t *watchedTool) differsIn(p definitionPrint) string {
	description, rest := true, true
	for _, k := range t.known {
		description = description && k.description != p.description
		rest = rest && k.rest != p.rest
	}
	switch {
	case description && rest:
		return "its description and its parameters"
	case description:
		return "its description"
	case rest:
		return "its parameters"
	}
	// Each half was seen before, but not together.
	return "its definition"
}

// short is a few characters of the definition's hash, to tell one change
// from another in a log without showing any of the definition.
func (p definitionPrint) short() string {
	sum := sha256.Sum256(append(p.description[:], p.rest[:]...))
	return hex.EncodeToString(sum[:4])
}

// ago says how long ago in words a person would use.
func ago(d time.Duration) string {
	switch {
	case d < time.Minute:
		return "less than a minute ago"
	case d < 2*time.Hour:
		return fmt.Sprintf("%d minutes ago", int(d.Minutes()))
	case d < 48*time.Hour:
		return fmt.Sprintf("%d hours ago", int(d.Hours()))
	}
	return fmt.Sprintf("%d days ago", int(d.Hours()/24))
}
