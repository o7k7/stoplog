package console

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/o7k7/stoplog/record"
)

func blockedCall(session, tool, finding string) record.Entry {
	e := toolCall(session, tool, record.Blocked)
	e.Findings = []record.Finding{{Type: finding, Severity: "high"}}
	return e
}

func demoLabels(tool string) []string {
	return map[string][]string{
		"send_email": {"sends"}, "http_post": {"sends"}, "delete_file": {"changes", "private"},
		"lookup_invoice": {"private"}, "fetch_page": {"outside"},
	}[tool]
}

// office is a record with two ordinary sessions and three in which
// something was noticed: an email sent too often, a post to a bad address,
// and a loop that was refused.
func office() []record.Entry {
	entries := []record.Entry{
		at(0, modelCall("ask-1", "billing", 400, 100)),
		at(1, toolCall("ask-1", "lookup_invoice", record.Allowed)),
		at(2, toolCall("ask-1", "send_email", record.Allowed)),
		at(3, modelCall("ask-1", "billing", 500, 100)),

		at(10, modelCall("ask-2", "billing", 200, 40)),
		at(11, toolCall("ask-2", "lookup_invoice", record.Allowed)),
		at(12, toolCall("ask-2", "lookup_invoice", record.Allowed)),
		at(13, toolCall("ask-2", "lookup_invoice", record.Allowed)),
		at(14, toolCall("ask-2", "send_email", record.Allowed)),
		at(15, toolCall("ask-2", "send_email", record.Allowed)),
		at(16, toolCall("ask-2", "send_email", record.Allowed)),

		at(20, modelCall("page", "support", 5000, 900)),
		at(21, toolCall("page", "fetch_page", record.Allowed)),
		at(22, blockedCall("page", "http_post", "suspicious_url")),

		at(30, toolCall("loop", "check_job", record.Allowed)),
		at(31, toolCall("loop", "check_job", record.Allowed)),
		at(32, record.Entry{Kind: record.KindRequestBlocked, Session: "loop", Role: "ops", Decision: record.Blocked}),
	}
	for i := range 9 {
		decision := record.Allowed
		if i == 8 {
			decision = record.Flagged
		}
		entries = append(entries, at(40+i, toolCall("reminders", "send_email", decision)))
	}
	return entries
}

func TestSuggest_GoesByTheOrdinarySessionsOnly(t *testing.T) {
	s := suggest(office(), demoLabels)

	if s.Sessions != 5 || s.Ordinary != 2 || !s.Thin {
		t.Errorf("sessions %d, ordinary %d, thin %v; want 5, 2, true", s.Sessions, s.Ordinary, s.Thin)
	}
	want := []string{
		"TOOL_ALLOWLIST=lookup_invoice,send_email",
		// send_email: 3 in one session, twice that. All tools: 6 in one
		// session, and the floor of 20.
		"CALL_LIMITS=send_email:6;*:20",
		// The largest ordinary session used 1,100 tokens; three times that
		// is 3,300. The 5,900 of the session with the bad post don't count.
		"TOKEN_BUDGET=3300",
	}
	if !reflect.DeepEqual(s.Lines, want) {
		t.Errorf("lines:\n%s\nwant:\n%s", strings.Join(s.Lines, "\n"), strings.Join(want, "\n"))
	}
	if !reflect.DeepEqual(s.Limits, []limit{{Target: "send_email", Max: 6, Seen: 3}, {Target: "*", Max: 20, Seen: 6}}) {
		t.Errorf("limits: %+v", s.Limits)
	}
	if s.Budget == nil || *s.Budget != (budget{Tokens: 3300, Largest: 1100}) {
		t.Errorf("budget: %+v", s.Budget)
	}

	// Each tool the list leaves out, with the reason.
	left := map[string]leftOut{}
	for _, l := range s.LeftOut {
		left[l.Name] = l
	}
	if got := left["http_post"]; got.Why != "noticed" || got.Calls != 1 || !reflect.DeepEqual(got.Findings, []string{"suspicious_url"}) {
		t.Errorf("http_post: %+v", got)
	}
	for _, tool := range []string{"fetch_page", "check_job"} {
		if got := left[tool]; got.Why != "company" {
			t.Errorf("%s was called only beside something that was noticed: %+v", tool, got)
		}
	}
	if len(s.LeftOut) != 3 {
		t.Errorf("left out: %+v", s.LeftOut)
	}
}

func TestSuggest_SaysWhatItsSettingsWouldHaveReported(t *testing.T) {
	s := suggest(office(), demoLabels)

	got := map[string]flaggedSession{}
	for _, f := range s.WouldFlag {
		got[f.ID] = f
	}
	if len(got) != 3 || s.WouldFlagCalls != 7 {
		t.Fatalf("would report %d calls in %d sessions, want 7 in 3: %+v", s.WouldFlagCalls, len(got), s.WouldFlag)
	}
	// Nine reminders against a limit of six.
	if f := got["reminders"]; f.Calls != 3 || !reflect.DeepEqual(f.OverLimit, []counts{{Name: "send_email", Calls: 3}}) || len(f.Unlisted) != 0 {
		t.Errorf("reminders: %+v", f)
	}
	// Both of its tools are off the list, and it used more than the budget.
	if f := got["page"]; f.Calls != 2 || !f.OverBudget || f.Tokens != 5900 ||
		!reflect.DeepEqual(f.Unlisted, []counts{{Name: "fetch_page", Calls: 1}, {Name: "http_post", Calls: 1}}) {
		t.Errorf("page: %+v", f)
	}
	if f := got["loop"]; f.Calls != 2 || f.Role != "ops" {
		t.Errorf("loop: %+v", f)
	}
	// The sessions it was made from never go past it.
	for _, id := range []string{"ask-1", "ask-2"} {
		if _, reported := got[id]; reported {
			t.Errorf("%s is an ordinary session and would be reported", id)
		}
	}
	if s.WouldFlag[0].ID != "reminders" {
		t.Errorf("the session with the most calls comes first: %+v", s.WouldFlag)
	}
}

func TestSuggest_ALimitPerToolNeedsALabel(t *testing.T) {
	// Without labels there is no telling which tool deserves its own limit.
	s := suggest(office(), nil)
	if s.Labelled || !reflect.DeepEqual(s.Limits, []limit{{Target: "*", Max: 20, Seen: 6}}) {
		t.Errorf("labelled %v, limits %+v", s.Labelled, s.Limits)
	}

	// A tool that reads gets none; one that changes something gets the
	// floor even when it was called once; a busy session raises the limit
	// on all tools above its floor.
	var entries []record.Entry
	for range 14 {
		entries = append(entries, toolCall("a", "lookup_invoice", record.Allowed))
	}
	entries = append(entries, toolCall("a", "delete_file", record.Allowed))
	s = suggest(entries, demoLabels)
	want := []limit{{Target: "delete_file", Max: 5, Seen: 1}, {Target: "*", Max: 30, Seen: 15}}
	if !s.Labelled || !reflect.DeepEqual(s.Limits, want) {
		t.Errorf("limits %+v, want %+v", s.Limits, want)
	}
	if s.Budget != nil || strings.Contains(strings.Join(s.Lines, "\n"), "TOKEN_BUDGET") {
		t.Errorf("a record without token counts suggests no budget: %+v, %q", s.Budget, s.Lines)
	}
}

// Tool names come from a model's output, and the lines are there to be
// copied into a configuration. A name must never add an entry or a line.
func TestSuggest_AToolNameCannotWriteASetting(t *testing.T) {
	hostile := []string{
		"read_file,delete_everything",
		"x\nFAIL_CLOSED_TYPES=",
		"send;*:1000000",
		"*",
		"@sends",
		"a b",
		"tool:9",
		"",
		"$(rm -rf ~)",
		strings.Repeat("a", 200),
	}
	entries := []record.Entry{toolCall("s", "read_file", record.Allowed), toolCall("s", "mcp__files.read/v2-beta", record.Allowed)}
	for _, name := range hostile {
		entries = append(entries, toolCall("s", name, record.Allowed))
	}
	s := suggest(entries, func(string) []string { return []string{"sends"} })

	if !reflect.DeepEqual(s.Tools, []string{"mcp__files.read/v2-beta", "read_file"}) {
		t.Errorf("tools on the list: %q", s.Tools)
	}
	want := []string{"TOOL_ALLOWLIST=mcp__files.read/v2-beta,read_file", "CALL_LIMITS=mcp__files.read/v2-beta:5;read_file:5;*:24"}
	if !reflect.DeepEqual(s.Lines, want) {
		t.Errorf("lines: %q, want %q", s.Lines, want)
	}
	if len(s.LeftOut) != len(hostile) {
		t.Errorf("%d tools left out, want %d: %+v", len(s.LeftOut), len(hostile), s.LeftOut)
	}
	for _, l := range s.LeftOut {
		if l.Why != "name" {
			t.Errorf("%q was left out for %q, want its name", l.Name, l.Why)
		}
	}
	// Left off the list, its calls would be reported like any other
	// unlisted tool's.
	if len(s.WouldFlag) != 1 || s.WouldFlag[0].Calls != len(hostile) {
		t.Errorf("would report: %+v", s.WouldFlag)
	}
}

func TestSuggest_NothingToGoBy(t *testing.T) {
	for name, entries := range map[string][]record.Entry{
		"an empty record":               nil,
		"only sessions that went wrong": {toolCall("s", "send_email", record.Blocked), toolCall("t", "send_email", record.Flagged)},
	} {
		s := suggest(entries, demoLabels)
		if len(s.Lines) != 0 || s.Ordinary != 0 || len(s.WouldFlag) != 0 {
			t.Errorf("%s: %+v", name, s)
		}
		// The page reads these as lists.
		raw, _ := json.Marshal(s)
		for _, list := range []string{`"lines":[]`, `"tools":[]`, `"limits":[]`, `"would_flag":[]`} {
			if !strings.Contains(string(raw), list) {
				t.Errorf("%s: %s is not an empty list in %s", name, list, raw)
			}
		}
	}
	if s := suggest([]record.Entry{toolCall("s", "send_email", record.Blocked)}, nil); len(s.LeftOut) != 1 || s.LeftOut[0].Why != "noticed" {
		t.Errorf("a tool that was only ever blocked is still named: %+v", s.LeftOut)
	}
}

func TestSuggest_ManyOrdinarySessionsAreEnoughToGoBy(t *testing.T) {
	var entries []record.Entry
	for i := range thinBasis {
		entries = append(entries, toolCall(strings.Repeat("s", i+1), "read_file", record.Allowed))
	}
	if s := suggest(entries, nil); s.Thin || s.Ordinary != thinBasis {
		t.Errorf("thin %v with %d ordinary sessions", s.Thin, s.Ordinary)
	}
}

func TestRoundUp(t *testing.T) {
	for n, want := range map[int]int{0: 0, 99: 99, 100: 100, 101: 110, 1740: 1800, 3300: 3300, 123456: 130000, 990001: 1000000} {
		if got := roundUp(n); got != want {
			t.Errorf("roundUp(%d) = %d, want %d", n, got, want)
		}
	}
}

func TestSuggestion_IsServed(t *testing.T) {
	h := newHandler(fixed{entries: office()}, Info{Labels: demoLabels})
	res := get(t, h, "/api/suggestion", "127.0.0.1:8889")
	if res.Code != 200 || !strings.HasPrefix(res.Header().Get("Content-Type"), "application/json") {
		t.Fatalf("status %d, type %q", res.Code, res.Header().Get("Content-Type"))
	}
	var s suggestion
	if err := json.Unmarshal(res.Body.Bytes(), &s); err != nil {
		t.Fatal(err)
	}
	if len(s.Lines) != 3 || s.Ordinary != 2 || s.First == nil || s.Last == nil || !s.Last.After(*s.First) {
		t.Errorf("suggestion: %+v", s)
	}
}
