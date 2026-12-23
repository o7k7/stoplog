package console

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/o7k7/stoplog/record"
)

type fixed struct {
	entries []record.Entry
	dropped uint64
}

func (f fixed) Entries() []record.Entry { return f.entries }
func (f fixed) Dropped() uint64         { return f.dropped }

var noon = time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)

func at(minutes int, e record.Entry) record.Entry {
	e.Time = noon.Add(time.Duration(minutes) * time.Minute)
	return e
}

func toolCall(session, tool, decision string) record.Entry {
	return record.Entry{Kind: record.KindToolCall, Session: session, Tool: tool, Decision: decision, Prev: "abc"}
}

func modelCall(session, role string, in, out int) record.Entry {
	return record.Entry{Kind: record.KindModelCall, Session: session, Role: role, Model: "m-1",
		Tokens: &record.Tokens{Input: in, Output: out, Total: in + out}}
}

// sample is two sessions over two days: "billing" with a blocked call and
// a refused request, and "research", started by billing, with a flagged
// call and a finding reached later.
func sample() fixed {
	return fixed{dropped: 2, entries: []record.Entry{
		at(0, modelCall("billing", "support", 100, 10)),
		at(1, toolCall("billing", "lookup_order", record.Allowed)),
		at(2, toolCall("billing", "send_email", record.Blocked)),
		at(3, record.Entry{Kind: record.KindRequestBlocked, Session: "billing", Decision: record.Blocked}),
		at(24*60, record.Entry{Kind: record.KindModelCall, Session: "research", Parent: "billing", Role: "reader"}),
		at(24*60+1, toolCall("research", "lookup_order", record.Flagged)),
		at(24*60+2, record.Entry{Kind: record.KindFinding, Session: "research", Tool: "lookup_order", Decision: record.Flagged}),
		at(24*60+3, modelCall("research", "reader", 1000, 200)),
	}}
}

func newHandler(src Source, info Info) http.Handler { return Handler(src, info) }

func get(t *testing.T, h http.Handler, path, host string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, path, nil)
	if host != "" {
		req.Host = host
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	return w
}

func TestOverview_CountsTheRecord(t *testing.T) {
	h := &handler{src: sample(), loc: time.UTC, info: Info{
		Version: "v9", Listen: ":8888", Upstream: "https://api.example", RecordDir: "/var/record", RetentionDays: 30,
		Labels: func(tool string) []string {
			if tool == "send_email" {
				return []string{"sends"}
			}
			return nil
		},
	}}
	o := h.summarize()

	if want := (totals{Sessions: 2, ToolCalls: 3, Flagged: 2, Blocked: 2, ModelCalls: 3, Tokens: 1310}); o.Totals != want {
		t.Errorf("totals = %+v, want %+v", o.Totals, want)
	}
	if o.Record.Entries != 8 || o.Record.Dropped != 2 || o.Record.Oldest == nil || !o.Record.Oldest.Equal(noon) {
		t.Errorf("record = %+v", o.Record)
	}

	// The session used last comes first.
	if len(o.Sessions) != 2 || o.Sessions[0].ID != "research" || o.Sessions[1].ID != "billing" {
		t.Fatalf("sessions = %+v", o.Sessions)
	}
	research, billing := o.Sessions[0], o.Sessions[1]
	if research.Parent != "billing" || research.Role != "reader" || research.ToolCalls != 1 ||
		research.Flagged != 2 || research.Blocked != 0 || research.ModelCalls != 2 || research.Tokens != 1200 {
		t.Errorf("research = %+v", research)
	}
	if billing.ToolCalls != 2 || billing.Flagged != 0 || billing.Blocked != 2 || billing.Tokens != 110 ||
		!billing.First.Equal(noon) || !billing.Last.Equal(noon.Add(3*time.Minute)) {
		t.Errorf("billing = %+v", billing)
	}

	// The tool called most comes first.
	if len(o.Tools) != 2 || o.Tools[0].Name != "lookup_order" || o.Tools[1].Name != "send_email" {
		t.Fatalf("tools = %+v", o.Tools)
	}
	if lookup := o.Tools[0]; lookup.Calls != 2 || lookup.Flagged != 1 || lookup.Sessions != 2 || lookup.Labels != nil {
		t.Errorf("lookup_order = %+v", lookup)
	}
	if email := o.Tools[1]; email.Calls != 1 || email.Blocked != 1 || !reflect.DeepEqual(email.Labels, []string{"sends"}) {
		t.Errorf("send_email = %+v", email)
	}

	// The newest day comes first; an answer without token counts still
	// counts as a model call.
	wantDays := []cost{
		{Name: "2026-12-22", ModelCalls: 2, Input: 1000, Output: 200, Total: 1200},
		{Name: "2026-12-21", ModelCalls: 1, Input: 100, Output: 10, Total: 110},
	}
	if !reflect.DeepEqual(o.Days, wantDays) {
		t.Errorf("days = %+v, want %+v", o.Days, wantDays)
	}
	wantRoles := []cost{
		{Name: "reader", ModelCalls: 2, Input: 1000, Output: 200, Total: 1200},
		{Name: "support", ModelCalls: 1, Input: 100, Output: 10, Total: 110},
	}
	if !reflect.DeepEqual(o.Roles, wantRoles) {
		t.Errorf("roles = %+v, want %+v", o.Roles, wantRoles)
	}
}

func TestOverview_AnEmptyRecordStillAnswersWithLists(t *testing.T) {
	w := get(t, newHandler(fixed{}, Info{Listen: "127.0.0.1:8888"}), "/api/overview", "")
	if w.Code != http.StatusOK {
		t.Fatalf("status %d", w.Code)
	}
	// The page loops over these; null would break it.
	for _, list := range []string{`"sessions":[]`, `"tools":[]`, `"days":[]`, `"roles":[]`, `"users":[]`, `"listen":"127.0.0.1:8888"`} {
		if !strings.Contains(w.Body.String(), list) {
			t.Errorf("answer lacks %s: %s", list, w.Body)
		}
	}
}

func TestOverview_ListsOnlyTheNewestSessions(t *testing.T) {
	var src fixed
	for i := 0; i < maxSessions+7; i++ {
		src.entries = append(src.entries, at(i, toolCall(fmt.Sprintf("s%04d", i), "t", record.Allowed)))
	}
	o := (&handler{src: src, loc: time.UTC}).summarize()
	if len(o.Sessions) != maxSessions || o.MoreSessions != 7 || o.Totals.Sessions != maxSessions+7 {
		t.Errorf("listed %d, more %d, total %d", len(o.Sessions), o.MoreSessions, o.Totals.Sessions)
	}
	if !o.Sessions[0].Last.Equal(noon.Add(time.Duration(maxSessions+6) * time.Minute)) {
		t.Errorf("first listed session was last active at %v, want the newest", o.Sessions[0].Last)
	}
}

func TestSession_ReturnsItsEntriesInOrder(t *testing.T) {
	h := newHandler(sample(), Info{})
	w := get(t, h, "/api/session?id=billing", "")
	if w.Code != http.StatusOK {
		t.Fatalf("status %d: %s", w.Code, w.Body)
	}
	var d sessionDetail
	if err := json.Unmarshal(w.Body.Bytes(), &d); err != nil {
		t.Fatal(err)
	}
	if len(d.Entries) != 4 || d.Entries[1].Tool != "lookup_order" || d.Entries[2].Tool != "send_email" {
		t.Errorf("entries = %+v", d.Entries)
	}
	if d.Session.ToolCalls != 2 || d.Session.Blocked != 2 || d.Session.Tokens != 110 {
		t.Errorf("session = %+v", d.Session)
	}
	if !reflect.DeepEqual(d.Children, []string{"research"}) {
		t.Errorf("children = %v, want research", d.Children)
	}
	if strings.Contains(w.Body.String(), `"prev"`) {
		t.Error("the answer carries the files' hash chain")
	}

	if w := get(t, h, "/api/session?id=nobody", ""); w.Code != http.StatusNotFound {
		t.Errorf("unknown session: status %d, want 404", w.Code)
	}
}

func TestGuard_OnlyReads(t *testing.T) {
	h := newHandler(sample(), Info{})
	for _, method := range []string{http.MethodPost, http.MethodPut, http.MethodDelete, http.MethodOptions} {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest(method, "/api/overview", nil))
		if w.Code != http.StatusMethodNotAllowed {
			t.Errorf("%s: status %d, want 405", method, w.Code)
		}
	}
}

// A page on another site can point a name of its own at 127.0.0.1 and ask
// the visitor's browser to read from it. The request then arrives here
// with that name in its Host header.
func TestGuard_LocalConsoleRefusesOtherNames(t *testing.T) {
	local := newHandler(sample(), Info{LocalOnly: true})
	for host, want := range map[string]int{
		"127.0.0.1:8889":      http.StatusOK,
		"localhost:8889":      http.StatusOK,
		"[::1]:8889":          http.StatusOK,
		"localhost":           http.StatusOK,
		"attacker.example":    http.StatusForbidden,
		"attacker.example:80": http.StatusForbidden,
		"192.168.1.20:8889":   http.StatusForbidden,
		"localhost.evil.test": http.StatusForbidden,
	} {
		if w := get(t, local, "/api/overview", host); w.Code != want {
			t.Errorf("Host %q: status %d, want %d", host, w.Code, want)
		}
	}
	// Made reachable from elsewhere on purpose, it answers to any name.
	if w := get(t, newHandler(sample(), Info{}), "/api/overview", "stoplog.internal:8889"); w.Code != http.StatusOK {
		t.Errorf("console not limited to this machine: status %d", w.Code)
	}
}

func TestIsLocalAddr(t *testing.T) {
	for addr, want := range map[string]bool{
		"127.0.0.1:8889": true,
		"localhost:8889": true,
		"[::1]:8889":     true,
		":8889":          false,
		"0.0.0.0:8889":   false,
		"10.0.0.5:8889":  false,
		"nonsense":       false,
	} {
		if got := IsLocalAddr(addr); got != want {
			t.Errorf("IsLocalAddr(%q) = %v, want %v", addr, got, want)
		}
	}
}

func TestPage_IsServedWithItsContentPolicy(t *testing.T) {
	h := newHandler(sample(), Info{})
	for path, kind := range map[string]string{
		"/":             "text/html",
		"/app.js":       "javascript",
		"/style.css":    "text/css",
		"/api/overview": "application/json",
	} {
		w := get(t, h, path, "")
		if w.Code != http.StatusOK {
			t.Errorf("%s: status %d", path, w.Code)
			continue
		}
		if got := w.Header().Get("Content-Type"); !strings.Contains(got, kind) {
			t.Errorf("%s: Content-Type %q, want %s", path, got, kind)
		}
		if got := w.Header().Get("Content-Security-Policy"); !strings.Contains(got, "script-src 'self'") || strings.Contains(got, "unsafe") {
			t.Errorf("%s: Content-Security-Policy %q", path, got)
		}
		if w.Header().Get("X-Content-Type-Options") != "nosniff" {
			t.Errorf("%s: no X-Content-Type-Options", path)
		}
		if got := w.Header().Get("Access-Control-Allow-Origin"); got != "" {
			t.Errorf("%s: answers to other sites (%q)", path, got)
		}
	}
}

// Tool names, arguments and finding details come from a model's output.
// The page stays safe as long as it never turns text into HTML or script,
// and the content policy holds only while the page has nothing inline.
func TestPage_NeverBuildsHTMLFromText(t *testing.T) {
	script, err := static.ReadFile("static/app.js")
	if err != nil {
		t.Fatal(err)
	}
	for _, banned := range []string{"innerHTML", "outerHTML", "insertAdjacentHTML", "document.write", "eval(", "new Function", "srcdoc"} {
		if strings.Contains(string(script), banned) {
			t.Errorf("app.js uses %s", banned)
		}
	}
	page, err := static.ReadFile("static/index.html")
	if err != nil {
		t.Fatal(err)
	}
	for _, banned := range []string{"<style", "style=", "onclick=", "onload=", "javascript:", "http://", "https://", "<script>"} {
		if strings.Contains(string(page), banned) {
			t.Errorf("index.html has %s", banned)
		}
	}
}

// When agents say who they work for, sessions carry the user and tokens
// are counted per user. When none does, there is no such list.
func TestOverview_EndUsers(t *testing.T) {
	if o := (&handler{src: sample(), loc: time.UTC}).summarize(); len(o.Users) != 0 {
		t.Errorf("users without any agent naming one: %+v", o.Users)
	}

	as := func(user string, e record.Entry) record.Entry { e.User = user; return e }
	entries := []record.Entry{
		at(0, as("anna", modelCall("a", "support", 100, 10))),
		at(1, as("anna", toolCall("a", "lookup_order", record.Allowed))),
		at(2, as("ben", modelCall("b", "support", 1000, 200))),
		at(3, as("anna", modelCall("c", "support", 50, 5))),
		at(4, modelCall("d", "batch", 7, 3)),
	}
	o := (&handler{src: fixed{entries: entries}, loc: time.UTC}).summarize()
	want := []cost{
		{Name: "ben", ModelCalls: 1, Input: 1000, Output: 200, Total: 1200},
		{Name: "anna", ModelCalls: 2, Input: 150, Output: 15, Total: 165},
		{Name: "", ModelCalls: 1, Input: 7, Output: 3, Total: 10},
	}
	if !reflect.DeepEqual(o.Users, want) {
		t.Errorf("users = %+v, want %+v", o.Users, want)
	}
	users := map[string]string{}
	for _, s := range o.Sessions {
		users[s.ID] = s.User
	}
	if !reflect.DeepEqual(users, map[string]string{"a": "anna", "b": "ben", "c": "anna", "d": ""}) {
		t.Errorf("session users: %v", users)
	}
}

// With a budget per user, the page gets the budget and what each user
// has used of it today.
func TestOverview_UserBudget(t *testing.T) {
	as := func(user string, e record.Entry) record.Entry { e.User = user; return e }
	entries := []record.Entry{
		at(-24*60, as("anna", modelCall("old", "support", 900, 100))), // yesterday
		at(0, as("anna", modelCall("a", "support", 100, 10))),
		at(1, as("anna", modelCall("b", "support", 50, 5))),
		at(2, as("ben", modelCall("c", "support", 7, 3))),
	}
	h := &handler{src: fixed{entries: entries}, loc: time.UTC, info: Info{UserBudget: 150},
		clock: func() time.Time { return noon.Add(3 * time.Hour) }}
	o := h.summarize()
	if o.UserBudget != 150 {
		t.Errorf("budget %d", o.UserBudget)
	}
	today := map[string]int{}
	for _, u := range o.Users {
		today[u.Name] = u.Today
	}
	if !reflect.DeepEqual(today, map[string]int{"anna": 165, "ben": 10}) {
		t.Errorf("used today: %v", today)
	}
	if o.Users[0].Name != "anna" || o.Users[0].Total != 1165 {
		t.Errorf("anna over the whole record: %+v", o.Users[0])
	}
}
