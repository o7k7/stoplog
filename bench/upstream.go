package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// base is the clock every timestamp in this program is read from: the
// scripted model and the load run in one process, so the model can write
// the time it sent something into the answer and the load can subtract.
var base = time.Now()

func now() int64 { return int64(time.Since(base)) }

// model is a stand-in for a model provider that answers Chat Completions
// requests from a script. It costs almost nothing per request, so that
// what is measured is the path to it and back.
//
// Every answer says when the model had the whole request (the X-Bench-In
// header) and when each part of the answer was sent: the X-Bench-Out
// header for a plain answer, a leading "t" field in every chunk of a
// streamed one. Stoplog passes all three on unchanged.
type model struct {
	think time.Duration // wait before the first byte of an answer
	gap   time.Duration // wait between the chunks of a streamed answer

	plain []byte   // the plain answer
	text  [][]byte // a streamed answer in words: each chunk without its opening brace
	tool  [][]byte // a streamed answer that ends in a tool call
}

// usage is deliberately small: the sessions here must stay inside the
// default token budget, or every request would be reported.
const usage = `"usage":{"prompt_tokens":900,"completion_tokens":60,"total_tokens":960}`

func newModel(think, gap time.Duration, chunks int) *model {
	m := &model{think: think, gap: gap}

	const head = `"id":"chatcmpl-bench","object":"chat.completion.chunk","created":1766620800,"model":"bench",`
	chunk := func(delta, finish string) []byte {
		return []byte(head + `"choices":[{"index":0,"delta":` + delta + `,"finish_reason":` + finish + `}]}`)
	}
	last := []byte(head + `"choices":[],` + usage + `}`)

	words := strings.Fields(strings.Repeat("Invoice 1042 was paid on 18 December and nothing else is open for this customer. ", chunks/14+1))

	// Words only: a first chunk with the role, the words, a chunk that
	// says the answer is finished, and the token counts.
	m.text = append(m.text, chunk(`{"role":"assistant","content":""}`, "null"))
	for i := 0; len(m.text) < chunks-2; i++ {
		word, _ := json.Marshal(words[i%len(words)] + " ")
		m.text = append(m.text, chunk(`{"content":`+string(word)+`}`, "null"))
	}
	m.text = append(m.text, chunk(`{}`, `"stop"`), last)

	// A few words, then one tool call: its name, then its arguments in
	// pieces, the way a provider streams them.
	arguments := `{"to":"anna.keller@example.com","subject":"Invoice 1042","body":"Hi Anna, invoice 1042 was paid on 18 December. Nothing is open on your account, so there is nothing you need to do. Kind regards, the billing team"}`
	said := chunks / 4
	pieces := chunks - said - 4
	m.tool = append(m.tool, chunk(`{"role":"assistant","content":""}`, "null"))
	for i := 0; i < said; i++ {
		word, _ := json.Marshal(words[i%len(words)] + " ")
		m.tool = append(m.tool, chunk(`{"content":`+string(word)+`}`, "null"))
	}
	m.tool = append(m.tool, chunk(`{"tool_calls":[{"index":0,"id":"call_bench","type":"function","function":{"name":"send_email","arguments":""}}]}`, "null"))
	for i := 0; i < pieces; i++ {
		part, _ := json.Marshal(arguments[i*len(arguments)/pieces : (i+1)*len(arguments)/pieces])
		m.tool = append(m.tool, chunk(`{"tool_calls":[{"index":0,"function":{"arguments":`+string(part)+`}}]}`, "null"))
	}
	m.tool = append(m.tool, chunk(`{}`, `"tool_calls"`), last)

	m.plain = []byte(`{"id":"chatcmpl-bench","object":"chat.completion","created":1766620800,"model":"bench","choices":[{"index":0,"message":{"role":"assistant","content":` +
		`"Invoice 1042 was paid on 18 December and nothing else is open for this customer."},"finish_reason":"stop"}],` + usage + `}`)
	return m
}

func (m *model) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		io.WriteString(w, "ok")
		return
	}
	body, err := io.ReadAll(r.Body)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	w.Header().Set("X-Bench-In", strconv.FormatInt(now(), 10))
	time.Sleep(m.think)

	if !bytes.Contains(body, []byte(`"stream":true`)) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Content-Length", strconv.Itoa(len(m.plain)))
		w.Header().Set("X-Bench-Out", strconv.FormatInt(now(), 10))
		w.Write(m.plain)
		return
	}

	chunks := m.text
	if bytes.Contains(body, []byte(`"model":"bench-tool"`)) {
		chunks = m.tool
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	flusher, _ := w.(http.Flusher)
	buf := make([]byte, 0, 512)
	for i, c := range chunks {
		if i > 0 {
			time.Sleep(m.gap)
		}
		buf = append(buf[:0], `data: {"t":`...)
		buf = strconv.AppendInt(buf, now(), 10)
		buf = append(buf, ',')
		buf = append(buf, c...)
		buf = append(buf, "\n\n"...)
		if _, err := w.Write(buf); err != nil {
			return
		}
		if flusher != nil {
			flusher.Flush()
		}
	}
	fmt.Fprint(w, "data: [DONE]\n\n")
}
