package proxy

import (
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// Agents working at the same time must not each open a new connection to
// the provider for every request: the connections of one round of
// requests are there for the next.
func TestUpstreamConnectionsAreReused(t *testing.T) {
	const agents = 20

	var opened atomic.Int64
	var arrived sync.WaitGroup
	release := make(chan struct{})
	upstream := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		arrived.Done()
		<-release // hold every request of a round until all of them are in
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"choices":[{"message":{"role":"assistant","content":"ok"}}]}`)
	}))
	upstream.Config.ConnState = func(_ net.Conn, state http.ConnState) {
		if state == http.StateNew {
			opened.Add(1)
		}
	}
	upstream.Start()
	defer upstream.Close()

	target, _ := url.Parse(upstream.URL)
	sidecar := httptest.NewServer(New(Config{Upstream: target, DetectionTimeout: time.Second}, nil, nil, nil))
	defer sidecar.Close()

	round := func() {
		release = make(chan struct{})
		arrived.Add(agents)
		var done sync.WaitGroup
		for i := 0; i < agents; i++ {
			done.Add(1)
			go func() {
				defer done.Done()
				resp, err := http.Post(sidecar.URL+"/v1/chat/completions", "application/json", strings.NewReader(`{"messages":[]}`))
				if err != nil {
					t.Error(err)
					return
				}
				io.Copy(io.Discard, resp.Body)
				resp.Body.Close()
			}()
		}
		arrived.Wait()
		close(release)
		done.Wait()
	}

	round()
	first := opened.Load()
	if first != agents {
		t.Fatalf("%d requests at once opened %d connections", agents, first)
	}
	for i := 0; i < 3; i++ {
		round()
	}
	if again := opened.Load() - first; again != 0 {
		t.Errorf("three more rounds of %d requests opened %d new connections, want 0", agents, again)
	}
}
