package detect

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/o7k7/stoplog/proxy"
	"github.com/o7k7/stoplog/record"
)

func TestUserBudget_CountsEachUserAndSaysWhenOneGetsThere(t *testing.T) {
	b := NewUserBudget(1000)
	now := time.Now()

	if b.Add("anna", 600, now) {
		t.Error("600 of 1000 is not the budget")
	}
	if used, over := b.Used("anna"); used != 600 || over {
		t.Errorf("anna: %d, over %v", used, over)
	}
	if !b.Add("anna", 400, now) {
		t.Error("the answer that reaches the budget should say so")
	}
	// Said once: the user stays over, and going further is not news.
	if b.Add("anna", 5000, now) {
		t.Error("reported a second time")
	}
	if used, over := b.Used("anna"); used != 6000 || !over {
		t.Errorf("anna: %d, over %v", used, over)
	}
	// Another user has a budget of their own.
	if used, over := b.Used("ben"); used != 0 || over || b.Add("ben", 999, now) {
		t.Errorf("ben: %d, over %v", used, over)
	}
	// Nobody, and nothing, is not counted.
	if b.Add("", 5000, now) || b.Add("cara", 0, now) || b.Add("cara", -5, now) {
		t.Error("counted a request without a user or without tokens")
	}
	if _, over := b.Used(""); over {
		t.Error("a request without a user is over a budget")
	}
}

func TestUserBudget_StartsAgainEveryDay(t *testing.T) {
	b := NewUserBudget(1000)
	clock := time.Date(2026, 12, 23, 23, 50, 0, 0, time.Local)
	b.now = func() time.Time { return clock }

	b.Add("anna", 1200, clock)
	if _, over := b.Used("anna"); !over {
		t.Fatal("anna should be over today")
	}
	// Tokens from another day, as the record's files hold them at start,
	// don't count toward today.
	if b.Add("ben", 5000, clock.Add(-24*time.Hour)) {
		t.Error("yesterday's tokens were counted")
	}
	if used, _ := b.Used("ben"); used != 0 {
		t.Errorf("ben has %d of yesterday's tokens today", used)
	}

	clock = clock.Add(20 * time.Minute) // past midnight
	if used, over := b.Used("anna"); used != 0 || over {
		t.Errorf("after midnight anna has %d, over %v", used, over)
	}
	if !b.Add("anna", 1000, clock) {
		t.Error("a new day, and the budget can be reached again")
	}
}

func TestUserBudget_OffAndBounded(t *testing.T) {
	for _, off := range []*UserBudget{nil, NewUserBudget(0), NewUserBudget(-5)} {
		if off.Limit() != 0 || off.Add("anna", 1<<30, time.Now()) {
			t.Errorf("a budget that is off limits someone: %+v", off)
		}
		if _, over := off.Used("anna"); over {
			t.Error("over a budget that is off")
		}
	}
	b := NewUserBudget(10)
	for i := range maxBudgetUsers + 50 {
		b.Add(fmt.Sprint("user-", i), 1, time.Now())
	}
	if len(b.used) != maxBudgetUsers {
		t.Errorf("%d users counted, want at most %d", len(b.used), maxBudgetUsers)
	}
	// One who is counted stays counted.
	if !b.Add("user-0", 9, time.Now()) {
		t.Error("a user counted before the limit is no longer followed")
	}
}

// asUser sends one request for user in session through a proxy built on d
// and sink, to a provider whose every answer costs 150 tokens. It returns
// the status and whether the provider was reached.
func asUser(t *testing.T, d *ProxyDetector, sink *CostSink, session, user string) (status int, reached bool) {
	t.Helper()
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reached = true
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"model":"m","choices":[{"message":{"role":"assistant","content":"ok"}}],"usage":{"prompt_tokens":120,"completion_tokens":30,"total_tokens":150}}`)
	}))
	defer provider.Close()
	u, _ := url.Parse(provider.URL)
	h := proxy.New(proxy.Config{Upstream: u, DetectionTimeout: time.Second}, d, sink, d)

	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"m","messages":[{"role":"user","content":"hi"}]}`))
	req.Header.Set("X-Stoplog-Session", session)
	if user != "" {
		req.Header.Set("X-Stoplog-User", user)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec.Code, reached
}

func TestUserBudget_ThroughTheProxy(t *testing.T) {
	for _, blocking := range []bool{false, true} {
		policy := DefaultPolicy()
		if blocking {
			policy.FailClosedTypes = map[string]struct{}{UserTokenBudgetExceeded: {}}
		}
		d, sink, rec := recorded(policy, false)
		users := NewUserBudget(250) // two answers of 150 tokens
		d.LimitUsers(users)
		sink.LimitUsers(users)

		// Anna's second conversation takes her past the budget. Both go
		// through: the tokens are only known once the answer is there.
		for _, session := range []string{"anna-1", "anna-2"} {
			if status, reached := asUser(t, d, sink, session, "anna"); status != 200 || !reached {
				t.Fatalf("blocking=%v %s: status %d, reached %v", blocking, session, status, reached)
			}
		}
		found := rec.of(record.KindFinding)
		if len(found) != 1 || found[0].Session != "anna-2" || found[0].User != "anna" || found[0].Decision != record.Flagged ||
			found[0].Findings[0].Type != UserTokenBudgetExceeded || !strings.Contains(found[0].Findings[0].Detail, "300 of the 250 tokens") {
			t.Fatalf("blocking=%v: findings in the record: %+v", blocking, found)
		}
		// The finding says how much, not who: the name is the agent's.
		if strings.Contains(found[0].Findings[0].Detail, "anna") {
			t.Errorf("the detail names the user: %q", found[0].Findings[0].Detail)
		}

		// Her third conversation is where the budget bites, if it is set
		// to. Either way it is not reported a second time.
		status, reached := asUser(t, d, sink, "anna-3", "anna")
		if blocking && (status != http.StatusForbidden || reached) {
			t.Errorf("anna over budget: status %d, reached the provider %v", status, reached)
		}
		if !blocking && (status != 200 || !reached) {
			t.Errorf("reporting only: status %d, reached %v", status, reached)
		}
		if n := len(rec.of(record.KindFinding)); n != 1 {
			t.Errorf("blocking=%v: %d findings recorded, want the one", blocking, n)
		}
		if refused := rec.of(record.KindRequestBlocked); blocking && (len(refused) != 1 || refused[0].User != "anna" || refused[0].Session != "anna-3") {
			t.Errorf("refused requests in the record: %+v", refused)
		}

		// Ben, and a request for nobody, are not Anna.
		for _, who := range []string{"ben", ""} {
			if status, reached := asUser(t, d, sink, "other-"+who, who); status != 200 || !reached {
				t.Errorf("blocking=%v user %q: status %d, reached %v", blocking, who, status, reached)
			}
		}
	}
}
