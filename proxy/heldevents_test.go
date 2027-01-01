package proxy

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/o7k7/stoplog/transport"
)

// smallHold makes the hold limit and the blocks a fraction of what they
// are, so that a file of 12 KB shows what one of 400 KB would.
func smallHold(tb testing.TB) {
	old := maxHeldBytes
	maxHeldBytes = 192 << 10
	lowerPackBlock(tb, 16<<10)
	tb.Cleanup(func() { maxHeldBytes = old })
}

func lowerPackBlock(tb testing.TB, n int) {
	old := packBlock
	packBlock = n
	tb.Cleanup(func() { packBlock = old })
}

// Whatever is written, moved and read in whatever steps, the bytes come out
// as they went in.
func TestEventQueue_KeepsOrder(t *testing.T) {
	lowerPackBlock(t, 100)
	rnd := rand.New(rand.NewSource(1))
	for range 200 {
		var held, out eventQueue
		var want, got bytes.Buffer
		buf := make([]byte, 300)
		for range 40 {
			part := bytes.Repeat([]byte{byte('a' + rnd.Intn(26))}, rnd.Intn(250))
			want.Write(part)
			if rnd.Intn(4) == 0 {
				out.take(&held)
				out.Write(part)
			} else {
				held.Write(part)
				held.pack()
			}
			if rnd.Intn(3) == 0 {
				n, _ := out.Read(buf[:1+rnd.Intn(299)])
				got.Write(buf[:n])
			}
		}
		out.take(&held)
		if _, err := io.Copy(&got, &out); err != nil || !held.empty() || !out.empty() {
			t.Fatalf("err=%v, left over: %d and %d bytes", err, held.size(), out.size())
		}
		if !bytes.Equal(got.Bytes(), want.Bytes()) {
			t.Fatalf("in  %q\nout %q", want.Bytes(), got.Bytes())
		}
	}
}

func TestEventQueue_Events(t *testing.T) {
	lowerPackBlock(t, 30)
	var q eventQueue
	want := []string{"data: one\n\n", "data: " + strings.Repeat("long ", 50) + "\r\n\r\n", "data: three\n\n", "data: cut o"}
	for _, ev := range want {
		q.Write([]byte(ev))
		q.pack()
	}
	var got []string
	q.events(func(ev []byte) { got = append(got, string(ev)) })
	if strings.Join(got, "|") != strings.Join(want, "|") || !q.empty() {
		t.Errorf("got %q, want %q", got, want)
	}
}

// chattyStream is a call to write_file with args, sent the way OpenAI
// does: a few characters in each event, some 350 bytes around them.
func chattyStream(format transport.StreamFormat, args string) string {
	var b strings.Builder
	n := 0
	for i := 0; i < len(args); i += 4 {
		part, _ := json.Marshal(args[i:min(i+4, len(args))])
		n++
		switch format {
		case transport.FormatAnthropic:
			b.WriteString(anthropicEvents("content_block_delta", fmt.Sprintf(`{"type":"content_block_delta","index":1,"delta":{"type":"input_json_delta","partial_json":%s}}`, part)))
		case transport.FormatResponses:
			b.WriteString(anthropicEvents("response.function_call_arguments.delta", fmt.Sprintf(`{"type":"response.function_call_arguments.delta","sequence_number":%d,"item_id":"fc_0123456789abcdef0123456789abcdef","output_index":0,"delta":%s,"obfuscation":"%x"}`, n, part, rand.Int63())))
		default:
			b.WriteString(openAIEvents(fmt.Sprintf(`{"id":"chatcmpl-AbCdEfGhIjKlMnOpQrStUvWxYz012","object":"chat.completion.chunk","created":1790000000,"model":"some-model-2026-08-07","service_tier":"default","system_fingerprint":"fp_0123456789","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"arguments":%s}}]},"logprobs":null,"finish_reason":null}],"usage":null,"obfuscation":"%x"}`, part, rand.Int63())))
		}
	}
	whole, _ := json.Marshal(args)
	switch format {
	case transport.FormatAnthropic:
		return anthropicText + anthropicEvents("content_block_start", `{"type":"content_block_start","index":1,"content_block":{"type":"tool_use","id":"toolu_1","name":"write_file","input":{}}}`) +
			b.String() + anthropicEvents("content_block_stop", `{"type":"content_block_stop","index":1}`,
			"message_delta", `{"type":"message_delta","delta":{"stop_reason":"tool_use"},"usage":{"output_tokens":4242}}`, "message_stop", `{"type":"message_stop"}`)
	case transport.FormatResponses:
		item := fmt.Sprintf(`{"type":"function_call","id":"fc_0123456789abcdef0123456789abcdef","call_id":"call_1","name":"write_file","arguments":%s}`, whole)
		return anthropicEvents("response.output_item.added", `{"type":"response.output_item.added","sequence_number":0,"output_index":0,"item":{"type":"function_call","id":"fc_0123456789abcdef0123456789abcdef","call_id":"call_1","name":"write_file","arguments":""}}`) +
			b.String() + anthropicEvents("response.output_item.done", fmt.Sprintf(`{"type":"response.output_item.done","sequence_number":%d,"output_index":0,"item":%s}`, n+1, item),
			"response.completed", fmt.Sprintf(`{"type":"response.completed","sequence_number":%d,"response":{"output":[%s]}}`, n+2, item))
	}
	return openAIText + openAIEvents(`{"id":"chatcmpl-1","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"call_1","type":"function","function":{"name":"write_file","arguments":""}}]}}]}`) + b.String() + openAIDone
}

// fileArgs is a write_file call with about n bytes of varied text.
func fileArgs(n int, end string) string {
	var b strings.Builder
	for i := 0; b.Len() < n; i++ {
		fmt.Fprintf(&b, "line %d of the file holds %x\n", i, i*7919)
	}
	args, _ := json.Marshal(map[string]string{"content": b.String() + end})
	return string(args)
}

var streamFormats = map[string]transport.StreamFormat{"chat": transport.FormatChat, "responses": transport.FormatResponses, "anthropic": transport.FormatAnthropic}

// A file whose events take several times the hold limit is held to its end
// and checked whole.
func TestGate_LongCallInSmallPieces(t *testing.T) {
	smallHold(t)
	const big = 12 << 10
	for name, format := range streamFormats {
		provider := transport.OpenAI
		if format == transport.FormatAnthropic {
			provider = transport.Anthropic
		}
		stream := chattyStream(format, fileArgs(big, "the end"))
		if len(stream) < 2*maxHeldBytes {
			t.Fatalf("%s: a stream of %d bytes shows nothing", name, len(stream))
		}
		insp := &decidingInspector{block: true}
		if got := runGate(t, provider, stream, insp, false); got != stream {
			t.Errorf("%s: an allowed call was changed: %d bytes of %d", name, len(got), len(stream))
		}
		if insp.asked != 0 || len(insp.seen()) != 1 || !bytes.Contains(insp.seen()[0], []byte("the end")) {
			t.Errorf("%s: not checked whole (given up %d times)", name, insp.asked)
		}

		stream = chattyStream(format, fileArgs(big, "../../etc/passwd"))
		got := runGate(t, provider, stream, &fakeInspector{blockOn: "etc/passwd"}, false)
		if !strings.Contains(got, "stoplog_policy_block") || strings.Contains(got, "write_file") {
			t.Errorf("%s: what its last bytes hold was not blocked: %.200q", name, got)
		}
		if format == transport.FormatResponses {
			if next := fmt.Sprintf(`"sequence_number":%d`, strings.Count(stream, "sequence_number")); !strings.Contains(got, next) {
				t.Errorf("the error event does not go on counting, want %s: %s", next, got)
			}
		}
	}
}

// The notice that takes the place of a long call is made from the events
// at both ends of it.
func TestGate_LongCallBlockedWithMessage(t *testing.T) {
	smallHold(t)
	for _, name := range []string{"chat", "anthropic"} {
		provider := transport.OpenAI
		if name == "anthropic" {
			provider = transport.Anthropic
		}
		req := httptest.NewRequest(http.MethodPost, "/", nil)
		cfg := Config{DetectionTimeout: 50 * time.Millisecond, OnBlock: BlockWithMessage}
		stream := chattyStream(streamFormats[name], fileArgs(12<<10, "../../etc/passwd"))
		g := newToolCallGate(io.NopCloser(strings.NewReader(stream)), req, cfg, &fakeInspector{blockOn: "etc/passwd"}, provider)
		out, err := io.ReadAll(g)
		got := string(out)
		if err != nil || !strings.Contains(got, "[Stoplog]") || toolCallsIn(provider, out) != 0 {
			t.Errorf("%s: err=%v, got %.400q", name, err, got)
		}
		if want := map[string]string{"chat": `"id":"chatcmpl-1"`, "anthropic": `"output_tokens":4242`}[name]; !strings.Contains(got, want) {
			t.Errorf("%s: %s is missing: %s", name, want, got)
		}
	}
}

// A long call stays small in memory while it is held, and a stream that
// never ends is given up on, however well it packs.
func TestGate_HeldMemoryIsBounded(t *testing.T) {
	smallHold(t)
	hold := func(stream io.Reader) (g *toolCallGate, most int) {
		g = newToolCallGate(io.NopCloser(stream), httptest.NewRequest(http.MethodPost, "/", nil), Config{DetectionTimeout: time.Second}, &fakeInspector{}, transport.OpenAI)
		for g.srcErr == nil && g.state != gateReleased && g.held.total < 8<<20 {
			g.fill()
			most = max(most, g.held.size()+g.pending.Len())
		}
		return g, most
	}
	stream := chattyStream(transport.FormatChat, fileArgs(12<<10, ""))
	if _, most := hold(strings.NewReader(strings.TrimSuffix(stream, openAIDone))); most > len(stream)/7 {
		t.Errorf("%d bytes of events took %d bytes while held", len(stream), most)
	}

	open := openAIEvents(`{"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"c","function":{"name":"write_file","arguments":""}}]}}]}`)
	for name, event := range map[string]string{
		"endless arguments": `{"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"arguments":"aaaa"}}]}}]}`,
		"endless names":     `{"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"name":"a"}}]}}]}`,
		"endless calls":     `{"choices":[{"index":0,"delta":{"tool_calls":[{}]}}]}`,
	} {
		if name == "endless calls" {
			event = `{"type":"response.output_item.added","item":{"type":"function_call"}}`
		}
		r := io.MultiReader(strings.NewReader(open), &repeating{data: []byte(strings.Repeat(openAIEvents(event), 1000))})
		// Packed, 8 MB of these take a fraction of the limit.
		if g, _ := hold(r); g.state != gateReleased || g.srcErr != nil {
			t.Errorf("%s: still held after %d bytes, calls take %d", name, g.held.total, g.asm.Size())
		}
	}
}

// repeating reads data again and again.
type repeating struct {
	data []byte
	at   int
}

func (r *repeating) Read(p []byte) (int, error) {
	n := copy(p, r.data[r.at:])
	r.at = (r.at + n) % len(r.data)
	return n, nil
}

// slowPerKB needs its time for every KB it reads, and blocks.
type slowPerKB time.Duration

func (s slowPerKB) Inspect(ctx context.Context, _ *http.Request, body []byte) (bool, []byte, error) {
	select {
	case <-time.After(time.Duration(s) * time.Duration(len(body)>>10)):
		return true, nil, errors.New("blocked")
	case <-ctx.Done():
		return false, nil, ctx.Err()
	}
}

// Padding a call must not carry it past the check by running out its time.
func TestGate_LongCallGetsMoreTime(t *testing.T) {
	stream := chattyStream(transport.FormatChat, fileArgs(40<<10, ""))
	req := httptest.NewRequest(http.MethodPost, "/", nil)
	g := newToolCallGate(io.NopCloser(strings.NewReader(stream)), req, Config{DetectionTimeout: 60 * time.Millisecond}, slowPerKB(2*time.Millisecond), transport.OpenAI)
	out, err := io.ReadAll(g)
	if err != nil || !strings.Contains(string(out), "stoplog_policy_block") {
		t.Errorf("err=%v: a check of 80 ms for 40 KB was cut off", err)
	}
}
