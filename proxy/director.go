package proxy

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"strings"
	"unicode"

	"github.com/o7k7/stoplog/transport"
)

// newDirector rewrites an inbound request (originally addressed to the
// sidecar, via OPENAI_BASE_URL/ANTHROPIC_BASE_URL pointing here) so it goes
// to the real upstream provider instead. Path, query and headers (including
// the customer's Authorization) pass through unmodified, except
// Stoplog's own headers and Accept-Encoding.
//
// Accept-Encoding is dropped so Go's transport negotiates compression with
// the provider itself and hands back a decompressed body. Passed through,
// a client asking for gzip (most SDKs do by default) would get a body the
// response checks and token accounting can't parse, and they would
// silently see nothing. The sidecar-to-agent hop is local, so serving it
// uncompressed costs nothing. A client asking for identity keeps it (the
// transport then leaves compression off end to end).
func newDirector(cfg Config) func(*http.Request) {
	upstream := cfg.Upstream
	return func(req *http.Request) {
		req.URL.Scheme = upstream.Scheme
		req.URL.Host = upstream.Host
		req.Host = upstream.Host
		req.Header.Del("X-Stoplog-Session")
		req.Header.Del("X-Stoplog-Parent-Session")
		req.Header.Del("X-Stoplog-Agent-Role")
		req.Header.Del("X-Stoplog-User")
		if !strings.EqualFold(strings.TrimSpace(req.Header.Get("Accept-Encoding")), "identity") {
			req.Header.Del("Accept-Encoding")
		}
	}
}

// stashStoplogHeaders copies Stoplog-specific headers into r's context
// and returns the updated request. Called before ServeHTTP hands off to the
// reverse proxy — the director strips these headers from the outgoing clone,
// but context is inherited by the clone so resp.Request still carries them.
func stashStoplogHeaders(r *http.Request, userIDKey string) *http.Request {
	ctx := r.Context()
	if s := r.Header.Get("X-Stoplog-Session"); s != "" {
		ctx = context.WithValue(ctx, CtxSession, s)
	}
	if s := r.Header.Get("X-Stoplog-Parent-Session"); s != "" {
		ctx = context.WithValue(ctx, CtxParentSession, s)
	}
	if s := r.Header.Get("X-Stoplog-Agent-Role"); s != "" {
		ctx = context.WithValue(ctx, CtxRole, s)
	}
	if u := userID(r.Header.Get("X-Stoplog-User"), userIDKey); u != "" {
		ctx = context.WithValue(ctx, CtxUser, u)
	}
	return r.WithContext(ctx)
}

// maxUserID bounds an end user's id as Stoplog keeps it.
const maxUserID = 128

// userID is the end user a request is made for, as Stoplog keeps it: the
// X-Stoplog-User header's value, on one line and bounded, since the agent
// may pass on whatever its own user typed as a name.
//
// With a key, what is kept is a keyed hash of that value instead: the same
// user always gets the same id, so sessions and tokens can be counted per
// person, but the id says nothing about who it is to someone without the
// key. The key matters: a plain hash of an email address is undone by
// hashing a list of addresses.
//
// Stoplog can't check the value. It is whatever the agent sends, and is
// only as true as the agent is.
func userID(header, key string) string {
	id := strings.Join(strings.FieldsFunc(header, unicode.IsControl), " ")
	id = strings.TrimSpace(id)
	if runes := []rune(id); len(runes) > maxUserID {
		id = string(runes[:maxUserID])
	}
	if id == "" || key == "" {
		return id
	}
	mac := hmac.New(sha256.New, []byte(key))
	mac.Write([]byte(id))
	return "u-" + hex.EncodeToString(mac.Sum(nil)[:8])
}

// CallerKey returns the credential a request was sent with, which is what
// tells one caller from another when no session header is set: the
// Authorization header (OpenAI), or x-api-key (Anthropic) or api-key
// (Azure OpenAI). Empty if the request carries none.
func CallerKey(r *http.Request) string {
	for _, h := range []string{"Authorization", "X-Api-Key", "Api-Key"} {
		if v := r.Header.Get(h); v != "" {
			return v
		}
	}
	return ""
}

// withConversationSession gives a request that came without a session
// header a session of its own conversation: the caller's credential plus
// the conversation's first user message (transport.ConversationFingerprint).
// Without this every request made with one API key would share a single
// session, and budgets and loop counts would add up across conversations
// that have nothing to do with each other. Two end users who open with
// the same words are told apart by X-Stoplog-User, when the agent sends
// it. A request with the session header, or one that isn't a
// conversation, is returned unchanged.
func withConversationSession(r *http.Request, body []byte) *http.Request {
	if s, _ := r.Context().Value(CtxSession).(string); s != "" {
		return r
	}
	fp, ok := transport.ConversationFingerprint(body)
	if !ok {
		return r
	}
	key := CallerKey(r) + "\x00" + fp
	if user, _ := r.Context().Value(CtxUser).(string); user != "" {
		key += "\x00" + user
	}
	sum := sha256.Sum256([]byte(key))
	session := "auto-" + hex.EncodeToString(sum[:8])
	return r.WithContext(context.WithValue(r.Context(), CtxSession, session))
}
