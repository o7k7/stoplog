package proxy

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

// userRecorder notes the end user each request was made for.
type userRecorder struct{ users, sessions []string }

func (u *userRecorder) Detect(_ context.Context, r *http.Request, _ []byte) (bool, []byte, error) {
	user, _ := r.Context().Value(CtxUser).(string)
	session, _ := r.Context().Value(CtxSession).(string)
	u.users, u.sessions = append(u.users, user), append(u.sessions, session)
	return false, nil, nil
}

// askAs sends one request with the given headers and returns the user and
// the session the checks saw, and the headers the provider got.
func askAs(t *testing.T, key string, headers map[string]string) (user, session string, upstream http.Header) {
	t.Helper()
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstream = r.Header.Clone()
		io.WriteString(w, `{}`)
	}))
	defer provider.Close()
	u, _ := url.Parse(provider.URL)

	rec := &userRecorder{}
	h := New(Config{Upstream: u, DetectionTimeout: time.Second, UserIDKey: key}, rec, nil, nil)
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions",
		strings.NewReader(`{"messages":[{"role":"user","content":"where is my order?"}]}`))
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	h.ServeHTTP(httptest.NewRecorder(), req)
	if len(rec.users) != 1 {
		t.Fatalf("detector ran %d times", len(rec.users))
	}
	return rec.users[0], rec.sessions[0], upstream
}

func TestUser_IsKeptAndNotSentOn(t *testing.T) {
	user, _, upstream := askAs(t, "", map[string]string{"X-Stoplog-User": "anna@example.com", "Authorization": "Bearer k"})
	if user != "anna@example.com" {
		t.Errorf("user %q", user)
	}
	// It is Stoplog's header, like the session's: the provider never sees it.
	if upstream.Get("X-Stoplog-User") != "" || upstream.Get("Authorization") != "Bearer k" {
		t.Errorf("headers the provider got: %v", upstream)
	}
	if user, _, _ := askAs(t, "", map[string]string{"Authorization": "Bearer k"}); user != "" {
		t.Errorf("a request without the header has the user %q", user)
	}
}

// The value can be whatever the agent's own user typed as a name.
func TestUserID_IsOneBoundedLine(t *testing.T) {
	for name, tc := range map[string]struct{ header, want string }{
		"plain":         {"customer-7731", "customer-7731"},
		"spaces around": {"  anna@example.com \t", "anna@example.com"},
		"control bytes": {"anna\x00\x1b[31m\x7fk", "anna [31m k"},
		"only blanks":   {" \t ", ""},
		"not ASCII":     {"Jürgen Müller", "Jürgen Müller"},
		"a script":      {"<script>alert(1)</script>", "<script>alert(1)</script>"},
	} {
		if got := userID(tc.header, ""); got != tc.want {
			t.Errorf("%s: %q, want %q", name, got, tc.want)
		}
	}
	if got := userID(strings.Repeat("é", 500), ""); len([]rune(got)) != maxUserID {
		t.Errorf("a long id is kept at %d characters", len([]rune(got)))
	}
}

func TestUserID_WithAKeyIsAHashOnly(t *testing.T) {
	a := userID("anna@example.com", "secret-1")
	if !strings.HasPrefix(a, "u-") || len(a) != 18 || strings.Contains(a, "anna") {
		t.Errorf("hashed id %q", a)
	}
	// The same person is the same id, however the header was padded.
	if again := userID("  anna@example.com ", "secret-1"); again != a {
		t.Errorf("%q and %q for one person", a, again)
	}
	if other := userID("ben@example.com", "secret-1"); other == a {
		t.Error("two people share an id")
	}
	// Without the key the id can't be worked out from the address.
	if otherKey := userID("anna@example.com", "secret-2"); otherKey == a {
		t.Error("the id does not depend on the key")
	}
	if got := userID("", "secret-1"); got != "" {
		t.Errorf("no user became %q", got)
	}

	user, _, _ := askAs(t, "secret-1", map[string]string{"X-Stoplog-User": "anna@example.com"})
	if user != a {
		t.Errorf("the checks saw %q, want the hashed id %q", user, a)
	}
}

// Two people who open with the same words through one API key are two
// conversations, when the agent says who they are.
func TestSession_DerivedPerUser(t *testing.T) {
	key := map[string]string{"Authorization": "Bearer k"}
	_, none, _ := askAs(t, "", key)
	_, anna, _ := askAs(t, "", map[string]string{"Authorization": "Bearer k", "X-Stoplog-User": "anna"})
	_, ben, _ := askAs(t, "", map[string]string{"Authorization": "Bearer k", "X-Stoplog-User": "ben"})
	_, annaAgain, _ := askAs(t, "", map[string]string{"Authorization": "Bearer k", "X-Stoplog-User": "anna"})
	if anna == ben || anna == none || anna != annaAgain || !strings.HasPrefix(anna, "auto-") {
		t.Errorf("sessions: none %q, anna %q, ben %q, anna again %q", none, anna, ben, annaAgain)
	}
	// A request without the header keeps the session it had before the
	// header existed.
	if want := sessionFor(t, key, `{"messages":[{"role":"user","content":"where is my order?"}]}`); none != want {
		t.Errorf("session without a user changed: %q, want %q", none, want)
	}
	// The session header still wins.
	if _, named, _ := askAs(t, "", map[string]string{"X-Stoplog-Session": "mine", "X-Stoplog-User": "anna"}); named != "mine" {
		t.Errorf("session %q, want the header's", named)
	}
}
