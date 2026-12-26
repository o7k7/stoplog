package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"slices"
	"strconv"
	"sync"
	"time"
)

// A kind of request the load sends.
const (
	kindText  = "text"  // streamed, answered in words
	kindTool  = "tool"  // streamed, answer ends in a tool call
	kindPlain = "plain" // not streamed
)

// times are what was measured, in nanoseconds, one value per request
// unless said otherwise. All of them leave out the model's own waiting.
type times struct {
	Up    []int64 // from sending the request to the model having all of it
	First []int64 // Up, plus the first chunk's way back (a plain answer: the whole answer's)
	Chunk []int64 // the way back of every chunk of a streamed answer
	End   []int64 // the way back of a streamed answer's last chunk

	Requests int
	Errors   int
	Seconds  float64
}

func (t *times) add(o *times) {
	t.Up = append(t.Up, o.Up...)
	t.First = append(t.First, o.First...)
	t.Chunk = append(t.Chunk, o.Chunk...)
	t.End = append(t.End, o.End...)
	t.Requests += o.Requests
	t.Errors += o.Errors
	t.Seconds += o.Seconds
}

// quantile is the value below which share q of the values lie.
func quantile(v []int64, q float64) time.Duration {
	if len(v) == 0 {
		return 0
	}
	s := slices.Clone(v)
	slices.Sort(s)
	return time.Duration(s[min(len(s)-1, int(q*float64(len(s))))])
}

type load struct {
	client *http.Client
	run    int // numbers the runs, so that no two share a session
}

func newLoad() *load {
	return &load{client: &http.Client{Transport: &http.Transport{
		MaxIdleConns:        0,
		MaxIdleConnsPerHost: 1 << 14,
		DisableCompression:  true,
	}}}
}

// agent is one agent in the middle of a task. Each request it sends is
// the one before with one more tool call and its result, as an agent's
// requests are: a system prompt, eight tools, and a history of tool calls
// and results that starts out about size bytes long. No two calls in it
// are alike, so nothing in it is a loop, and nothing in it is a finding.
type agent struct {
	worker, turns int
	// A request is head, the messages so far, then tail, which closes
	// the list and has the rest of the request.
	head, tail []byte
}

var agentTools = []string{"lookup_customer", "lookup_invoice", "search_orders", "get_shipping_status"}

const agentResult = "{\"status\":\"ok\",\"customer\":{\"name\":\"Anna Keller\",\"since\":\"2021-03-14\",\"plan\":\"Team\",\"seats\":5},\"invoices\":[{\"number\":\"1042\",\"amount\":\"145.00 EUR\",\"issued\":\"2026-12-01\",\"paid\":\"2026-12-18\"},{\"number\":\"1017\",\"amount\":\"145.00 EUR\",\"issued\":\"2026-11-01\",\"paid\":\"2026-11-09\"}],\"note\":\"The customer wrote on 12 December to ask for the invoice again, and it was sent the same day. Nothing is overdue, and the next invoice is due on 1 January.\"}"

func newAgent(worker, size int, kind string) *agent {
	tools := make([]any, 0, 8)
	for _, name := range []string{"lookup_customer", "lookup_invoice", "search_orders", "send_email", "create_ticket", "update_ticket", "list_products", "get_shipping_status"} {
		tools = append(tools, map[string]any{"type": "function", "function": map[string]any{
			"name":        name,
			"description": "Part of the support desk's toolbox. Call it with the fields below; it answers with a JSON document describing what it found or did, or with an error text.",
			"parameters": map[string]any{"type": "object", "required": []string{"id"}, "properties": map[string]any{
				"id":    map[string]any{"type": "string", "description": "The number of the customer, invoice, order or ticket this is about."},
				"query": map[string]any{"type": "string", "description": "What to look for, in the customer's own words where possible."},
				"limit": map[string]any{"type": "integer", "description": "The most entries to return."},
			}},
		}})
	}
	messages := []any{
		map[string]any{"role": "system", "content": "You are the support desk's assistant. Answer customers' questions about their invoices, orders and deliveries. Look things up with the tools before you answer, never guess a number or a date, and write to a customer only when the task says so. Keep answers short and say what you did."},
		map[string]any{"role": "user", "content": fmt.Sprintf("Customer %d asks whether invoice 1042 has been paid and whether anything else is open. Check, and write to them if nothing is.", worker)},
	}
	model := "bench-text"
	if kind == kindTool {
		model = "bench-tool"
	}
	rest := map[string]any{"model": model, "tools": tools}
	if kind != kindPlain {
		rest["stream"] = true
		rest["stream_options"] = map[string]any{"include_usage": true}
	}

	a := &agent{worker: worker}
	first, _ := json.Marshal(messages)
	a.head = append([]byte(`{"messages":`), first[:len(first)-1]...)
	after, _ := json.Marshal(rest)
	a.tail = append([]byte(`],`), after[1:]...)
	for len(a.head)+len(a.tail) < size {
		a.turn()
	}
	return a
}

// turn adds one tool call and its result to the conversation.
func (a *agent) turn() {
	id := fmt.Sprintf("call_%d_%d", a.worker, a.turns)
	arguments, _ := json.Marshal(map[string]any{"id": fmt.Sprintf("%d-%d", 1000+a.worker, a.turns), "limit": 10})
	call, _ := json.Marshal(map[string]any{"role": "assistant", "content": nil, "tool_calls": []any{map[string]any{
		"id": id, "type": "function", "function": map[string]any{"name": agentTools[a.turns%len(agentTools)], "arguments": string(arguments)},
	}}})
	answer, _ := json.Marshal(map[string]any{"role": "tool", "tool_call_id": id, "content": agentResult})
	a.head = append(append(append(append(a.head, ','), call...), ','), answer...)
	a.turns++
}

// next returns the agent's next request: its conversation, one turn
// longer than in the request before.
func (a *agent) next() []byte {
	a.turn()
	body := make([]byte, 0, len(a.head)+len(a.tail))
	return append(append(body, a.head...), a.tail...)
}

// measure sends requests of one kind to target from streams workers at
// once, each sending one after another, and times them. Every worker is
// an agent with a session and a conversation of its own, which grows by
// one turn with each request. It starts at a moment of its own within the
// first cycle and pauses briefly between requests, so that the workers
// don't fall into step. Each sends one request that is not timed first:
// it opens the connections, and it is the one request in which Stoplog
// meets the whole conversation at once. warmed, if given, is called when
// every agent has sent that one and none has sent another.
func (l *load) measure(target, kind string, streams, requests, size int, cycle time.Duration, warmed func()) *times {
	l.run++
	total := &times{}
	var mu sync.Mutex
	var wg, warm sync.WaitGroup
	timed := make(chan struct{})
	for w := 0; w < streams; w++ {
		wg.Add(1)
		warm.Add(1)
		go func() {
			defer wg.Done()
			a := newAgent(w, size, kind)
			session := fmt.Sprintf("bench-%d-%d", l.run, w)
			local := &times{}
			time.Sleep(time.Duration(rand.Int64N(int64(cycle) + 1)))
			l.request(target, kind, session, a.next(), &times{})
			warm.Done()
			<-timed
			time.Sleep(time.Duration(rand.Int64N(int64(cycle) + 1)))
			for i := 0; i < requests; i++ {
				time.Sleep(time.Duration(rand.Int64N(int64(cycle)/10 + 1)))
				l.request(target, kind, session, a.next(), local)
			}
			mu.Lock()
			total.add(local)
			mu.Unlock()
		}()
	}
	warm.Wait()
	if warmed != nil {
		warmed()
	}
	started := time.Now()
	close(timed)
	wg.Wait()
	total.Seconds = time.Since(started).Seconds()
	return total
}

var dataPrefix = []byte(`data: {"t":`)

func (l *load) request(target, kind, session string, body []byte, out *times) {
	out.Requests++
	req, err := http.NewRequest(http.MethodPost, target+"/v1/chat/completions", bytes.NewReader(body))
	if err != nil {
		out.Errors++
		return
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer bench")
	req.Header.Set("X-Stoplog-Session", session)

	sent := now()
	resp, err := l.client.Do(req)
	if err != nil {
		out.Errors++
		return
	}
	defer resp.Body.Close()
	in, err := strconv.ParseInt(resp.Header.Get("X-Bench-In"), 10, 64)
	if err != nil || resp.StatusCode != http.StatusOK {
		io.Copy(io.Discard, resp.Body)
		out.Errors++
		return
	}
	up := in - sent

	if kind == kindPlain {
		_, err := io.Copy(io.Discard, resp.Body)
		done := now()
		left, err2 := strconv.ParseInt(resp.Header.Get("X-Bench-Out"), 10, 64)
		if err != nil || err2 != nil {
			out.Errors++
			return
		}
		out.Up = append(out.Up, up)
		out.First = append(out.First, up+done-left)
		return
	}

	r := bufio.NewReaderSize(resp.Body, 8<<10)
	first, last, chunks, finished := int64(-1), int64(0), 0, false
	for {
		line, err := r.ReadSlice('\n')
		if bytes.HasPrefix(line, dataPrefix) {
			got := now()
			digits := line[len(dataPrefix):]
			if i := bytes.IndexByte(digits, ','); i > 0 {
				if left, err := strconv.ParseInt(string(digits[:i]), 10, 64); err == nil {
					last = got - left
					if first < 0 {
						first = last
					}
					out.Chunk = append(out.Chunk, last)
					chunks++
				}
			}
		} else if bytes.HasPrefix(line, []byte("data: [DONE]")) {
			finished = true
		}
		if err != nil {
			break
		}
	}
	if !finished || chunks == 0 {
		out.Chunk = out.Chunk[:len(out.Chunk)-chunks]
		out.Errors++
		return
	}
	out.Up = append(out.Up, up)
	out.First = append(out.First, up+first)
	out.End = append(out.End, last)
}
