package console

import (
	"fmt"
	"math"
	"net/http"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/o7k7/stoplog/record"
)

// The suggestion turns the record into settings: which tools to allow, how
// many calls and how many tokens one session may use. It goes by the
// ordinary sessions only, the ones in which no check flagged or blocked
// anything, because a session that went wrong is the thing the settings
// are meant to stop, not to permit.
//
// It is a starting point for a person to read, never something Stoplog
// applies: the record holds what the agents did, not what they should do.

const (
	// A limit on one tool is toolLimitFactor times the most calls seen in
	// one ordinary session, and at least toolLimitFloor, so that a tool
	// seen once is not limited to one call.
	toolLimitFactor = 2
	toolLimitFloor  = 5
	// The limit on all tools together follows the same rule.
	anyLimitFactor = 2
	anyLimitFloor  = 20
	// The token budget is budgetFactor times the largest ordinary session.
	budgetFactor = 3
	// thinBasis is the number of ordinary sessions below which the page
	// says that there is little to go by.
	thinBasis = 20
	// maxWouldFlag bounds the sessions listed as flagged by the suggestion.
	maxWouldFlag = 50

	anyTool      = "*"
	labelChanges = "changes"
	labelSends   = "sends"
)

// writable is a tool name that can stand in a setting. Tool names come
// from a model's output, and a setting is a line a person copies: a name
// with a comma, a semicolon or a line break in it would add entries, or
// whole settings, that nobody chose.
var writable = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_./-]{0,127}$`)

type suggestion struct {
	// Sessions is how many sessions the record holds, Ordinary how many of
	// them the suggestion goes by.
	Sessions int        `json:"sessions"`
	Ordinary int        `json:"ordinary"`
	Thin     bool       `json:"thin"`
	First    *time.Time `json:"first,omitempty"`
	Last     *time.Time `json:"last,omitempty"`

	// Lines are the settings, as NAME=value.
	Lines []string `json:"lines"`

	Tools   []string  `json:"tools"`
	LeftOut []leftOut `json:"left_out"`
	Limits  []limit   `json:"limits"`
	Budget  *budget   `json:"budget,omitempty"`
	// Labelled says that at least one tool has a label. Without labels
	// there is no telling which tools deserve a limit of their own.
	Labelled bool `json:"labelled"`

	// WouldFlag lists the sessions in the record that the suggested
	// settings would have reported, the most calls first.
	WouldFlag      []flaggedSession `json:"would_flag"`
	WouldFlagMore  int              `json:"would_flag_more"`
	WouldFlagCalls int              `json:"would_flag_calls"`
}

// leftOut is a tool that was called and is not on the suggested list.
type leftOut struct {
	Name  string `json:"name"`
	Calls int    `json:"calls"`
	// Why is "name" (it can't be written in a setting), "noticed" (its own
	// calls were flagged or blocked) or "company" (it was called only in
	// sessions where something else was).
	Why      string   `json:"why"`
	Findings []string `json:"findings,omitempty"`
}

type limit struct {
	// Target is a tool name, or "*" for all tools together.
	Target string `json:"target"`
	Max    int    `json:"max"`
	// Seen is the most calls in one ordinary session.
	Seen int `json:"seen"`
}

type budget struct {
	Tokens int `json:"tokens"`
	// Largest is the most tokens one ordinary session used.
	Largest int `json:"largest"`
}

type flaggedSession struct {
	ID   string `json:"id"`
	Role string `json:"role,omitempty"`
	// Calls is how many of the session's tool calls would be reported.
	Calls      int      `json:"calls"`
	Unlisted   []counts `json:"unlisted"`
	OverLimit  []counts `json:"over_limit"`
	OverBudget bool     `json:"over_budget"`
	Tokens     int      `json:"tokens"`
}

// counts is a number of calls under a name: a tool, or a limit's target.
type counts struct {
	Name  string `json:"name"`
	Calls int    `json:"calls"`
}

// seen is what the record says about one session.
type seen struct {
	id, role string
	calls    []string // tool names, in order
	perTool  map[string]int
	tokens   int
	noticed  bool // a check flagged or blocked something in it
}

func suggest(entries []record.Entry, labels func(tool string) []string) suggestion {
	s := suggestion{Lines: []string{}, Tools: []string{}, LeftOut: []leftOut{}, Limits: []limit{}, WouldFlag: []flaggedSession{}}

	sessions := map[string]*seen{}
	var order []*seen
	toolCalls := map[string]int{}
	toolNoticed := map[string]int{}
	toolFindings := map[string]map[string]struct{}{}

	for i, e := range entries {
		if i == 0 {
			s.First = &entries[0].Time
		}
		s.Last = &entries[i].Time

		ses := sessions[e.Session]
		if ses == nil {
			ses = &seen{id: e.Session, perTool: map[string]int{}}
			sessions[e.Session] = ses
			order = append(order, ses)
		}
		if ses.role == "" {
			ses.role = e.Role
		}
		if e.Decision == record.Flagged || e.Decision == record.Blocked ||
			e.Kind == record.KindRequestBlocked || e.Kind == record.KindFinding {
			ses.noticed = true
		}
		switch e.Kind {
		case record.KindToolCall:
			ses.calls = append(ses.calls, e.Tool)
			ses.perTool[e.Tool]++
			toolCalls[e.Tool]++
			if e.Decision != record.Allowed {
				toolNoticed[e.Tool]++
				for _, f := range e.Findings {
					if toolFindings[e.Tool] == nil {
						toolFindings[e.Tool] = map[string]struct{}{}
					}
					toolFindings[e.Tool][f.Type] = struct{}{}
				}
			}
		case record.KindModelCall:
			if e.Tokens != nil {
				ses.tokens += e.Tokens.Total
			}
		}
	}
	s.Sessions = len(order)

	// What the ordinary sessions did.
	listed := map[string]bool{}
	mostPerTool := map[string]int{}
	mostCalls, mostTokens := 0, 0
	for _, ses := range order {
		if ses.noticed {
			continue
		}
		s.Ordinary++
		for tool, n := range ses.perTool {
			if writable.MatchString(tool) {
				listed[tool] = true
			}
			mostPerTool[tool] = max(mostPerTool[tool], n)
		}
		mostCalls = max(mostCalls, len(ses.calls))
		mostTokens = max(mostTokens, ses.tokens)
	}
	s.Thin = s.Ordinary < thinBasis

	for tool := range toolCalls {
		if listed[tool] {
			s.Tools = append(s.Tools, tool)
			continue
		}
		out := leftOut{Name: tool, Calls: toolCalls[tool], Why: "company"}
		switch {
		case !writable.MatchString(tool):
			out.Why = "name"
		case toolNoticed[tool] > 0:
			out.Why = "noticed"
			for f := range toolFindings[tool] {
				out.Findings = append(out.Findings, f)
			}
			sort.Strings(out.Findings)
		}
		s.LeftOut = append(s.LeftOut, out)
	}
	sort.Strings(s.Tools)
	sort.Slice(s.LeftOut, func(i, j int) bool { return s.LeftOut[i].Name < s.LeftOut[j].Name })

	// Limits: one for each listed tool that changes something or sends
	// data out, and one for all tools together.
	for _, tool := range s.Tools {
		for _, l := range labelsOf(labels, tool) {
			s.Labelled = true
			if l == labelChanges || l == labelSends {
				s.Limits = append(s.Limits, limit{Target: tool, Seen: mostPerTool[tool],
					Max: max(toolLimitFactor*mostPerTool[tool], toolLimitFloor)})
				break
			}
		}
	}
	if mostCalls > 0 {
		s.Limits = append(s.Limits, limit{Target: anyTool, Seen: mostCalls, Max: max(anyLimitFactor*mostCalls, anyLimitFloor)})
	}
	if mostTokens > 0 {
		s.Budget = &budget{Tokens: roundUp(budgetFactor * mostTokens), Largest: mostTokens}
	}

	if len(s.Tools) > 0 {
		s.Lines = append(s.Lines, "TOOL_ALLOWLIST="+strings.Join(s.Tools, ","))
	}
	if len(s.Limits) > 0 {
		parts := make([]string, len(s.Limits))
		for i, l := range s.Limits {
			parts[i] = l.Target + ":" + strconv.Itoa(l.Max)
		}
		s.Lines = append(s.Lines, "CALL_LIMITS="+strings.Join(parts, ";"))
	}
	if s.Budget != nil {
		s.Lines = append(s.Lines, fmt.Sprintf("TOKEN_BUDGET=%d", s.Budget.Tokens))
	}

	if len(s.Lines) > 0 {
		s.replay(order, listed)
	}
	return s
}

// replay counts what the suggested settings would have reported in the
// record they were made from: calls to tools that are not on the list,
// calls past a limit, and sessions over the token budget. It follows the
// rules the checks follow, on the record instead of on live traffic, so it
// is an estimate and not a second run of the checks.
func (s *suggestion) replay(order []*seen, listed map[string]bool) {
	for _, ses := range order {
		f := flaggedSession{ID: ses.id, Role: ses.role, Tokens: ses.tokens, Unlisted: []counts{}, OverLimit: []counts{}}
		unlisted := map[string]int{}
		over := map[string]int{}
		perTool := map[string]int{}
		for n, tool := range ses.calls {
			perTool[tool]++
			reported := false
			if len(s.Tools) > 0 && !listed[tool] {
				unlisted[tool]++
				reported = true
			}
			for _, l := range s.Limits {
				count := perTool[tool]
				if l.Target == anyTool {
					count = n + 1
				} else if l.Target != tool {
					continue
				}
				if count > l.Max {
					over[l.Target]++
					reported = true
				}
			}
			if reported {
				f.Calls++
			}
		}
		f.Unlisted = sorted(unlisted)
		f.OverLimit = sorted(over)
		f.OverBudget = s.Budget != nil && ses.tokens > s.Budget.Tokens
		if f.Calls == 0 && !f.OverBudget {
			continue
		}
		s.WouldFlagCalls += f.Calls
		s.WouldFlag = append(s.WouldFlag, f)
	}
	sort.SliceStable(s.WouldFlag, func(i, j int) bool { return s.WouldFlag[i].Calls > s.WouldFlag[j].Calls })
	if len(s.WouldFlag) > maxWouldFlag {
		s.WouldFlagMore = len(s.WouldFlag) - maxWouldFlag
		s.WouldFlag = s.WouldFlag[:maxWouldFlag]
	}
}

func sorted(m map[string]int) []counts {
	list := make([]counts, 0, len(m))
	for name, n := range m {
		list = append(list, counts{Name: name, Calls: n})
	}
	sort.Slice(list, func(i, j int) bool { return list[i].Name < list[j].Name })
	return list
}

func labelsOf(labels func(string) []string, tool string) []string {
	if labels == nil {
		return nil
	}
	return labels(tool)
}

// roundUp rounds a token count up to two significant digits, so that the
// budget reads as a number someone chose: 1,740 becomes 1,800.
func roundUp(n int) int {
	if n < 100 {
		return n
	}
	step := int(math.Pow10(len(strconv.Itoa(n)) - 2))
	return (n + step - 1) / step * step
}

func (h *handler) suggestion(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, suggest(h.src.Entries(), h.info.Labels))
}
