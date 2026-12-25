// Package proxy implements the sidecar's reverse-proxy core: a transparent
// passthrough to the real LLM provider with a hard-bounded synchronous
// detection hook and a non-blocking tap for async inspection.
package proxy

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httputil"

	"github.com/o7k7/stoplog/transport"
)

// New builds the sidecar's HTTP handler. detector, sink, and respDetector
// may be nil, in which case detection/capture are no-ops — Phase 2-4 wire
// in the real implementations.
func New(cfg Config, detector Detector, sink Sink, respDetector ResponseDetector) http.Handler {
	if detector == nil {
		detector = noopDetector{}
	}
	if sink == nil {
		sink = noopSink{}
	}
	if respDetector == nil {
		respDetector = noopResponseDetector{}
	}

	provider := transport.DetectProvider(cfg.Upstream.Host)
	rp := &httputil.ReverseProxy{
		Transport:      upstreamTransport(),
		Director:       newDirector(cfg),
		ModifyResponse: newResponseModifier(cfg, provider, respDetector, sink),
		ErrorHandler:   newErrorHandler(),
	}

	return &handler{cfg: cfg, detector: detector, proxy: rp}
}

// maxIdleUpstream is how many open connections to the provider are kept
// for the next request.
const maxIdleUpstream = 1024

// upstreamTransport is Go's default transport with room for more idle
// connections. The default keeps two per host, and the sidecar has one
// host: with more than two agents at work, most requests to a provider
// reached over HTTP/1.1 would open a connection of their own, and pay a
// TLS handshake for it. (Over HTTP/2, which OpenAI's and Anthropic's own
// APIs speak, one connection carries every request either way.)
func upstreamTransport() http.RoundTripper {
	base, ok := http.DefaultTransport.(*http.Transport)
	if !ok {
		return http.DefaultTransport
	}
	t := base.Clone()
	t.MaxIdleConns = maxIdleUpstream
	t.MaxIdleConnsPerHost = maxIdleUpstream
	return t
}

type handler struct {
	cfg      Config
	detector Detector
	proxy    *httputil.ReverseProxy
}

// ServeHTTP runs the bounded synchronous detection pass and then forwards
// the request, unless Detect explicitly asked to block it (an opt-in
// per-finding-type policy decision — see internal/detect.Policy). A slow
// detector still fails open: only a result that arrives within the budget
// can block or rewrite anything.
func (h *handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	// Stash Stoplog headers in context before forwarding. The director
	// strips them from the outgoing clone so they don't reach the upstream
	// provider, but resp.Request (which is that clone) is what CostSink and
	// Inspect receive — context is inherited by the clone so they can still
	// read the original values after the headers are gone.
	r = stashStoplogHeaders(r, h.cfg.UserIDKey)
	body := snapshotBody(r)
	r = withConversationSession(r, body)
	if requestsStream(body) {
		r = r.WithContext(context.WithValue(r.Context(), ctxStreamRequested, true))
	}

	ctx, cancel := context.WithTimeout(r.Context(), h.cfg.DetectionTimeout)
	defer cancel()

	type result struct {
		blocked   bool
		rewritten []byte
		err       error
	}
	done := make(chan result, 1)
	go func() {
		blocked, rewritten, err := h.detector.Detect(ctx, r, body)
		done <- result{blocked, rewritten, err}
	}()

	select {
	case res := <-done:
		if res.err != nil {
			log.Printf("detection finding: %s %s: %v", r.Method, r.URL.Path, res.err)
		}
		if res.blocked {
			h.refuse(w, r, body, res.err)
			return
		}
		if res.rewritten != nil {
			r.Body = io.NopCloser(bytes.NewReader(res.rewritten))
			r.ContentLength = int64(len(res.rewritten))
		}
	case <-ctx.Done():
		log.Printf("detection skipped (budget exceeded): %s %s", r.Method, r.URL.Path)
		if block, reason := notifySkipped(h.detector, r, "request", len(body)); block {
			h.refuse(w, r, body, reason)
			return
		}
	}

	h.proxy.ServeHTTP(w, r)
}

// refuse answers a request that is not forwarded: with an assistant
// message when the deployment asked for that and the request is for an API
// whose answers Stoplog can write, with the policy-block error otherwise.
func (h *handler) refuse(w http.ResponseWriter, r *http.Request, body []byte, reason error) {
	if h.cfg.OnBlock == BlockWithMessage && writeMessage(w, r, body, requestNotice(reason)) {
		return
	}
	writeBlocked(w, reason)
}

// writeBlocked responds in roughly the shape OpenAI/Anthropic SDKs expect
// from an API error (a top-level "error" object with a "message"), so a
// blocked request surfaces as a readable error in the customer's agent
// rather than a confusing parse failure.
func writeBlocked(w http.ResponseWriter, reason error) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusForbidden)
	w.Write(blockedBody(reason))
}

// blockedBody is the JSON body shape shared by both a request-side block
// (writeBlocked, above) and a response-side block (setBlockedResponse, in
// response.go) — from the agent's point of view the two should be
// indistinguishable.
func blockedBody(reason error) []byte {
	body, _ := json.Marshal(map[string]any{"error": blockedError(reason)})
	return body
}

// blockedError is the error object every block carries. The type is
// Stoplog's own, for an agent that wants to tell a block from any other
// error. The code is for clients that decide from an error's fields
// whether to send the request again: an error they can't place they take
// for the provider's fault and retry (the Vercel AI SDK does, three times
// over), and a block is not worth retrying.
func blockedError(reason error) map[string]any {
	return map[string]any{
		"message": blockMessage(reason),
		"type":    "stoplog_policy_block",
		"code":    "permission_denied",
		"param":   nil,
	}
}

// blockMessage is the human-readable reason every kind of block carries:
// the 403 bodies above and the in-stream error event (sseBlockEvent).
func blockMessage(reason error) string {
	msg := "request blocked by Stoplog policy"
	if reason != nil {
		msg = fmt.Sprintf("%s: %s", msg, reason.Error())
	}
	return msg
}

// snapshotBody reads the request body fully, restores r.Body so forwarding
// still sees the original bytes, and returns an immutable copy for the
// detector goroutine. Reading and restoring happens synchronously, before
// the detector goroutine starts, so there is no concurrent access to r.Body
// even if the detection budget is exceeded and the goroutine outlives it.
func snapshotBody(r *http.Request) []byte {
	if r.Body == nil || r.Body == http.NoBody {
		return nil
	}
	body, err := io.ReadAll(r.Body)
	r.Body.Close()
	if err != nil {
		body = nil
	}
	r.Body = io.NopCloser(bytes.NewReader(body))
	return body
}
