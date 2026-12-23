// Package console is the page built into Stoplog that shows the record of
// what the agent did: the sessions, each session's calls in order, the
// tools seen, the tokens used, and the settings the record suggests (see
// suggest.go). It only reads the record; nothing in it changes a setting
// or a policy.
//
// The page has no login. It is meant to listen on this machine only (see
// LocalOnly), and whoever makes it listen elsewhere decides who can reach
// it.
package console

import (
	"embed"
	"encoding/json"
	"io/fs"
	"net"
	"net/http"
	"sort"
	"time"

	"github.com/o7k7/stoplog/record"
)

//go:embed static
var static embed.FS

// Source is what the console reads. *record.Recorder is the one in use.
type Source interface {
	// Entries returns the entries held in memory, oldest first.
	Entries() []record.Entry
	// Dropped is how many entries were lost because they arrived faster
	// than they could be stored.
	Dropped() uint64
}

// Info is what the console says about the program it is part of.
type Info struct {
	Version string
	// Listen is the address agents send their model traffic to.
	Listen   string
	Upstream string
	// RecordDir is where the record's files are kept. Empty means the
	// record is in memory only and is lost when the program stops.
	RecordDir string
	// ArgumentValues says that argument values are recorded, masked.
	ArgumentValues bool
	// RetentionDays is how long the record's files are kept. Zero keeps
	// them all.
	RetentionDays int
	// UserBudget is the tokens one end user may use in a day. Zero when
	// there is no such budget.
	UserBudget int
	// Labels returns what a tool is said to do (see detect.ToolLabelNames),
	// or nothing for a tool without labels. May be nil.
	Labels func(tool string) []string
	// LocalOnly refuses requests that were not addressed to this machine
	// by name. Set it when the console listens on a loopback address: it
	// stops a web page elsewhere from reading the record through a name
	// it pointed at 127.0.0.1.
	LocalOnly bool
}

const (
	// maxSessions bounds the sessions listed on the first page. The
	// newest are kept.
	maxSessions = 500
	// policy for the page: its own files and its own address, nothing
	// else. Tool names, arguments and finding details come from a model's
	// output, so nothing on the page may be able to run as script.
	contentPolicy = "default-src 'none'; script-src 'self'; style-src 'self'; connect-src 'self'; img-src 'self' data:; base-uri 'none'; form-action 'none'; frame-ancestors 'none'"
)

type handler struct {
	src   Source
	info  Info
	files http.Handler
	// loc is the time zone days are counted in.
	loc *time.Location
	// clock is the time, for telling which day is today. Nil means the
	// real one.
	clock func() time.Time
}

func (h *handler) now() time.Time {
	if h.clock != nil {
		return h.clock()
	}
	return time.Now()
}

// Handler serves the console.
func Handler(src Source, info Info) http.Handler {
	sub, err := fs.Sub(static, "static")
	if err != nil {
		panic(err) // the directory is compiled in
	}
	h := &handler{src: src, info: info, files: http.FileServer(http.FS(sub)), loc: time.Local}
	mux := http.NewServeMux()
	mux.HandleFunc("/api/overview", h.overview)
	mux.HandleFunc("/api/session", h.session)
	mux.HandleFunc("/api/suggestion", h.suggestion)
	mux.Handle("/", h.files)
	return h.guard(mux)
}

// guard lets only reads through, refuses a request addressed to another
// name when the console is local, and sets the headers every answer gets.
func (h *handler) guard(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			http.Error(w, "the console only reads", http.StatusMethodNotAllowed)
			return
		}
		if h.info.LocalOnly && !isLocalName(r.Host) {
			http.Error(w, "the console answers on this machine only; set CONSOLE_ADDR to reach it from elsewhere", http.StatusForbidden)
			return
		}
		head := w.Header()
		head.Set("Content-Security-Policy", contentPolicy)
		head.Set("X-Content-Type-Options", "nosniff")
		head.Set("Referrer-Policy", "no-referrer")
		head.Set("Cache-Control", "no-store")
		next.ServeHTTP(w, r)
	})
}

// isLocalName reports whether a Host header names this machine.
func isLocalName(hostport string) bool {
	host := hostport
	if h, _, err := net.SplitHostPort(hostport); err == nil {
		host = h
	}
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// IsLocalAddr reports whether a listen address is reachable from this
// machine only.
func IsLocalAddr(addr string) bool {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return false
	}
	return isLocalName(host)
}

type overview struct {
	Version  string     `json:"version"`
	Listen   string     `json:"listen"`
	Upstream string     `json:"upstream"`
	Record   recordInfo `json:"record"`
	Totals   totals     `json:"totals"`
	Sessions []session  `json:"sessions"`
	// MoreSessions is how many older sessions are not listed.
	MoreSessions int    `json:"more_sessions"`
	Tools        []tool `json:"tools"`
	Days         []cost `json:"days"`
	Roles        []cost `json:"roles"`
	// Users is the tokens used per end user, as the agents named them.
	// Empty when no agent names its users.
	Users []cost `json:"users"`
	// UserBudget is the tokens one user may use in a day, zero when there
	// is no such budget. A user's Today is what counts against it.
	UserBudget int `json:"user_budget"`
}

type recordInfo struct {
	Dir            string `json:"dir"`
	ArgumentValues bool   `json:"argument_values"`
	RetentionDays  int    `json:"retention_days"`
	// Entries is how many entries the figures on the page are made from:
	// the ones held in memory.
	Entries int        `json:"entries"`
	Oldest  *time.Time `json:"oldest,omitempty"`
	Dropped uint64     `json:"dropped"`
}

type totals struct {
	Sessions   int `json:"sessions"`
	ToolCalls  int `json:"tool_calls"`
	Flagged    int `json:"flagged"`
	Blocked    int `json:"blocked"`
	ModelCalls int `json:"model_calls"`
	Tokens     int `json:"tokens"`
}

type session struct {
	ID     string    `json:"id"`
	Parent string    `json:"parent,omitempty"`
	Role   string    `json:"role,omitempty"`
	User   string    `json:"user,omitempty"`
	First  time.Time `json:"first"`
	Last   time.Time `json:"last"`
	// ToolCalls counts the calls the model asked for. Flagged and Blocked
	// count the ones a check reported or stopped; Blocked also counts
	// requests that were refused.
	ToolCalls  int `json:"tool_calls"`
	Flagged    int `json:"flagged"`
	Blocked    int `json:"blocked"`
	ModelCalls int `json:"model_calls"`
	Tokens     int `json:"tokens"`
}

type tool struct {
	Name     string    `json:"name"`
	Labels   []string  `json:"labels,omitempty"`
	Calls    int       `json:"calls"`
	Flagged  int       `json:"flagged"`
	Blocked  int       `json:"blocked"`
	Sessions int       `json:"sessions"`
	Last     time.Time `json:"last"`
}

// cost is the tokens used under one name: a day, an agent role or an end
// user.
type cost struct {
	Name       string `json:"name"`
	ModelCalls int    `json:"model_calls"`
	Input      int    `json:"input"`
	Output     int    `json:"output"`
	Total      int    `json:"total"`
	// Today is the part of Total used on the current day. Filled for
	// users only.
	Today int `json:"today,omitempty"`
}

func (c *cost) add(t *record.Tokens) {
	c.ModelCalls++
	if t != nil {
		c.Input += t.Input
		c.Output += t.Output
		c.Total += t.Total
	}
}

// count adds one entry to a session's figures.
func (s *session) count(e record.Entry) {
	if s.First.IsZero() || e.Time.Before(s.First) {
		s.First = e.Time
	}
	if e.Time.After(s.Last) {
		s.Last = e.Time
	}
	if s.Role == "" {
		s.Role = e.Role
	}
	if s.Parent == "" {
		s.Parent = e.Parent
	}
	if s.User == "" {
		s.User = e.User
	}
	switch e.Kind {
	case record.KindToolCall:
		s.ToolCalls++
		switch e.Decision {
		case record.Flagged:
			s.Flagged++
		case record.Blocked:
			s.Blocked++
		}
	case record.KindRequestBlocked:
		s.Blocked++
	case record.KindFinding:
		s.Flagged++
	case record.KindModelCall:
		s.ModelCalls++
		if e.Tokens != nil {
			s.Tokens += e.Tokens.Total
		}
	}
}

func (h *handler) summarize() overview {
	entries := h.src.Entries()
	o := overview{
		Version:  h.info.Version,
		Listen:   h.info.Listen,
		Upstream: h.info.Upstream,
		Record: recordInfo{
			Dir:            h.info.RecordDir,
			ArgumentValues: h.info.ArgumentValues,
			RetentionDays:  h.info.RetentionDays,
			Entries:        len(entries),
			Dropped:        h.src.Dropped(),
		},
		Sessions: []session{},
		Tools:    []tool{},
		Days:     []cost{},
		Roles:    []cost{},
		Users:    []cost{},

		UserBudget: h.info.UserBudget,
	}
	if len(entries) > 0 {
		o.Record.Oldest = &entries[0].Time
	}

	sessions := map[string]*session{}
	tools := map[string]*tool{}
	toolSessions := map[string]map[string]struct{}{}
	days := map[string]*cost{}
	roles := map[string]*cost{}
	users := map[string]*cost{}
	namedUser := false
	today := h.now().In(h.loc).Format("2006-01-02")

	for _, e := range entries {
		s := sessions[e.Session]
		if s == nil {
			s = &session{ID: e.Session}
			sessions[e.Session] = s
		}
		s.count(e)

		switch e.Kind {
		case record.KindToolCall:
			o.Totals.ToolCalls++
			t := tools[e.Tool]
			if t == nil {
				t = &tool{Name: e.Tool}
				tools[e.Tool] = t
				toolSessions[e.Tool] = map[string]struct{}{}
			}
			t.Calls++
			toolSessions[e.Tool][e.Session] = struct{}{}
			if e.Time.After(t.Last) {
				t.Last = e.Time
			}
			switch e.Decision {
			case record.Flagged:
				t.Flagged++
				o.Totals.Flagged++
			case record.Blocked:
				t.Blocked++
				o.Totals.Blocked++
			}
		case record.KindRequestBlocked:
			o.Totals.Blocked++
		case record.KindFinding:
			o.Totals.Flagged++
		case record.KindModelCall:
			o.Totals.ModelCalls++
			if e.Tokens != nil {
				o.Totals.Tokens += e.Tokens.Total
			}
			day := e.Time.In(h.loc).Format("2006-01-02")
			if days[day] == nil {
				days[day] = &cost{Name: day}
			}
			days[day].add(e.Tokens)
			if roles[e.Role] == nil {
				roles[e.Role] = &cost{Name: e.Role}
			}
			roles[e.Role].add(e.Tokens)
			if users[e.User] == nil {
				users[e.User] = &cost{Name: e.User}
			}
			users[e.User].add(e.Tokens)
			if e.Tokens != nil && day == today {
				users[e.User].Today += e.Tokens.Total
			}
			namedUser = namedUser || e.User != ""
		}
	}

	o.Totals.Sessions = len(sessions)
	for _, s := range sessions {
		o.Sessions = append(o.Sessions, *s)
	}
	sort.Slice(o.Sessions, func(i, j int) bool {
		a, b := o.Sessions[i], o.Sessions[j]
		if !a.Last.Equal(b.Last) {
			return a.Last.After(b.Last)
		}
		return a.ID < b.ID
	})
	if len(o.Sessions) > maxSessions {
		o.MoreSessions = len(o.Sessions) - maxSessions
		o.Sessions = o.Sessions[:maxSessions]
	}

	for name, t := range tools {
		t.Sessions = len(toolSessions[name])
		if h.info.Labels != nil {
			t.Labels = h.info.Labels(name)
		}
		o.Tools = append(o.Tools, *t)
	}
	sort.Slice(o.Tools, func(i, j int) bool {
		a, b := o.Tools[i], o.Tools[j]
		if a.Calls != b.Calls {
			return a.Calls > b.Calls
		}
		return a.Name < b.Name
	})

	for _, d := range days {
		o.Days = append(o.Days, *d)
	}
	sort.Slice(o.Days, func(i, j int) bool { return o.Days[i].Name > o.Days[j].Name })
	for _, r := range roles {
		o.Roles = append(o.Roles, *r)
	}
	sort.Slice(o.Roles, func(i, j int) bool {
		a, b := o.Roles[i], o.Roles[j]
		if a.Total != b.Total {
			return a.Total > b.Total
		}
		return a.Name < b.Name
	})
	// Only when some agent names its users: otherwise the one line would
	// say "nobody" and all the tokens.
	if namedUser {
		for _, u := range users {
			o.Users = append(o.Users, *u)
		}
		sort.Slice(o.Users, func(i, j int) bool {
			a, b := o.Users[i], o.Users[j]
			if a.Total != b.Total {
				return a.Total > b.Total
			}
			return a.Name < b.Name
		})
		if len(o.Users) > maxSessions {
			o.Users = o.Users[:maxSessions]
		}
	}
	return o
}

func (h *handler) overview(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, h.summarize())
}

type sessionDetail struct {
	Session session        `json:"session"`
	Entries []record.Entry `json:"entries"`
	// Children are the sessions that name this one as their parent.
	Children []string `json:"children"`
}

func (h *handler) session(w http.ResponseWriter, r *http.Request) {
	id := r.URL.Query().Get("id")
	d := sessionDetail{Session: session{ID: id}, Entries: []record.Entry{}, Children: []string{}}
	children := map[string]struct{}{}
	for _, e := range h.src.Entries() {
		if e.Parent == id && e.Session != id {
			children[e.Session] = struct{}{}
		}
		if e.Session != id {
			continue
		}
		d.Session.count(e)
		e.Prev = "" // the hash chain is for the files, not for the page
		d.Entries = append(d.Entries, e)
	}
	if len(d.Entries) == 0 {
		http.Error(w, "no entries for this session are held in memory", http.StatusNotFound)
		return
	}
	for c := range children {
		d.Children = append(d.Children, c)
	}
	sort.Strings(d.Children)
	writeJSON(w, d)
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	json.NewEncoder(w).Encode(v)
}
