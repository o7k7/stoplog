package detect

import (
	"fmt"
	"sync"
	"time"
)

// UserTokenBudgetExceeded is the finding for an end user who has used the
// tokens one user may use in a day.
const UserTokenBudgetExceeded = "user_token_budget_exceeded"

// maxBudgetUsers bounds the users counted in one day. One past it is not
// counted, and so not limited: Stoplog lets through what it can't follow.
const maxBudgetUsers = 100_000

// UserBudget counts the tokens each end user uses in a day, across all of
// that user's sessions, against one budget that is the same for every
// user. The session budget (Policy.TokenBudget) stops one conversation
// that costs too much; this stops one person, however many conversations
// they open: the free-tier user with an agent stuck retrying, who would
// otherwise use up what everyone shares.
//
// A user is whoever the agent says it is working for (X-Stoplog-User, see
// proxy.CtxUser). A request without that header belongs to no user and is
// not counted. Stoplog can't check the name, so the budget holds against
// users, not against an agent that makes names up.
//
// The day is the calendar day where Stoplog runs, and the counts are kept
// in memory: at midnight every user starts again, and so does every user
// when Stoplog restarts, unless the day's use is put back with Add (the
// program does that from the record's files).
//
// A nil *UserBudget is one that is turned off.
type UserBudget struct {
	limit int
	now   func() time.Time

	mu   sync.Mutex
	day  string
	used map[string]int
}

// NewUserBudget returns a budget of tokensPerDay for every user, or nil,
// which limits nobody, when that is not positive.
func NewUserBudget(tokensPerDay int) *UserBudget {
	if tokensPerDay <= 0 {
		return nil
	}
	return &UserBudget{limit: tokensPerDay, now: time.Now, used: map[string]int{}}
}

// Limit is the tokens one user may use in a day. Zero when turned off.
func (b *UserBudget) Limit() int {
	if b == nil {
		return 0
	}
	return b.limit
}

func dayOf(t time.Time) string { return t.Local().Format("2006-01-02") }

// today starts the counts over when the day has changed. Call it locked.
func (b *UserBudget) today() string {
	if day := dayOf(b.now()); day != b.day {
		b.day = day
		clear(b.used)
	}
	return b.day
}

// Add counts tokens that user used at the given time, and reports whether
// that took the user to the budget or past it for the first time today.
// Tokens used on another day than today are not counted, so the use of
// earlier days can be passed in without harm.
func (b *UserBudget) Add(user string, tokens int, at time.Time) (crossed bool) {
	if b == nil || user == "" || tokens <= 0 {
		return false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if dayOf(at) != b.today() {
		return false
	}
	before, known := b.used[user]
	if !known && len(b.used) >= maxBudgetUsers {
		return false
	}
	b.used[user] = before + tokens
	return before < b.limit && before+tokens >= b.limit
}

// Used is what user has used today, and whether that is the budget or more.
func (b *UserBudget) Used(user string) (tokens int, over bool) {
	if b == nil || user == "" {
		return 0, false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.today()
	tokens = b.used[user]
	return tokens, tokens >= b.limit
}

// finding is what is reported about a user at or past the budget. It does
// not name the user: the name is whatever the agent sent, and a finding's
// detail can end up in front of the model (ON_BLOCK=message). The session
// it belongs to is in the finding, and the record says whose that was.
func (b *UserBudget) finding(sessionID string, used int) Finding {
	return Finding{
		Type:      UserTokenBudgetExceeded,
		Severity:  SeverityHigh,
		SessionID: sessionID,
		Detail:    fmt.Sprintf("this user has used %d of the %d tokens one user may use in a day", used, b.limit),
	}
}
