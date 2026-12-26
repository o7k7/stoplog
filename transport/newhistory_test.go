package transport

import (
	"bytes"
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"
)

// newPart returns what of a whole history lies after the first n items.
func newPart(h *History, n int) (calls []ToolCall, results []ToolResult) {
	for _, c := range h.Calls {
		if c.Seq > n {
			calls = append(calls, c)
		}
	}
	for _, r := range h.Results() {
		if r.Seq > n {
			results = append(results, r)
		}
	}
	return calls, results
}

// checkAgainstWhole reads body along trail and compares what comes back
// with what reading the whole body gives. It returns the trail for body.
func checkAgainstWhole(t *testing.T, body string, trail []Mark, wantKept int) []Mark {
	t.Helper()
	whole, err := ExtractHistory([]byte(body))
	if err != nil {
		t.Fatalf("whole read failed: %v", err)
	}
	nh, ok := ExtractNewHistory([]byte(body), trail)
	if !ok {
		t.Fatalf("not read along the trail: %s", body)
	}
	if nh.Kept != wantKept {
		t.Fatalf("kept %d elements, want %d", nh.Kept, wantKept)
	}
	before := 0
	if nh.Kept > 0 {
		before = int(trail[nh.Kept-1].Items)
	}
	calls, results := newPart(whole, before)
	if !reflect.DeepEqual(nh.History.Calls, calls) {
		t.Fatalf("calls after %d items:\n got %+v\nwant %+v", before, nh.History.Calls, calls)
	}
	if got := nh.History.Results(); !reflect.DeepEqual(got, results) {
		t.Fatalf("results after %d items:\n got %+v\nwant %+v", before, got, results)
	}
	if !bytes.Equal(nh.History.Tools, whole.Tools) || !bytes.Equal(nh.History.Functions, whole.Functions) {
		t.Fatalf("tools = %s / %s, want %s / %s", nh.History.Tools, nh.History.Functions, whole.Tools, whole.Functions)
	}
	if got, want := nh.History.UserText(), whole.UserText(); got != want {
		t.Fatalf("user text = %q, want %q", got, want)
	}
	return append(append([]Mark(nil), trail[:nh.Kept]...), nh.Marks...)
}

func chatTurns(n int) []string {
	msgs := []string{`{"role":"system","content":"be brief"}`, `{"role":"user","content":"do \"the\" task\\"}`}
	for i := 0; i < n; i++ {
		msgs = append(msgs,
			fmt.Sprintf(`{"role":"assistant","content":null,"tool_calls":[{"id":"c%d","type":"function","function":{"name":"step_%d","arguments":"{\"n\":%d}"}}]}`, i, i, i),
			fmt.Sprintf(`{"role":"tool","tool_call_id":"c%d","content":"result ] } \" %d"}`, i, i))
	}
	return msgs
}

func chatBody(msgs []string) string {
	return `{"model":"m", "messages": [` + strings.Join(msgs, " ,\n ") + `], "tools":[{"type":"function","function":{"name":"step_0"}}],"stream":true}`
}

// A conversation that grows is read from where the request before ended,
// and what is read is what a whole read finds after that point.
func TestExtractNewHistory_ReadsOnlyWhatIsNew(t *testing.T) {
	var trail []Mark
	for n := 0; n <= 6; n++ {
		kept := 0
		if n > 0 {
			kept = 2 + 2*(n-1) // everything the request before carried
		}
		trail = checkAgainstWhole(t, chatBody(chatTurns(n)), trail, kept)
		if len(trail) != 2+2*n {
			t.Fatalf("trail has %d marks after %d turns", len(trail), n)
		}
	}
	// The same request again: nothing is new.
	nh, ok := ExtractNewHistory([]byte(chatBody(chatTurns(6))), trail)
	if !ok || nh.Kept != len(trail) || len(nh.Marks) != 0 || len(nh.History.Calls) != 0 {
		t.Fatalf("a repeated request read something again: ok=%v %+v", ok, nh)
	}
}

func TestExtractNewHistory_Anthropic(t *testing.T) {
	turn := func(i int) []string {
		return []string{
			fmt.Sprintf(`{"role":"assistant","content":[{"type":"text","text":"let me look"},{"type":"tool_use","id":"t%d","name":"read","input":{"path":"f%d"}}]}`, i, i),
			fmt.Sprintf(`{"role":"user","content":[{"type":"tool_result","tool_use_id":"t%d","content":[{"type":"text","text":"body %d"}]}]}`, i, i),
		}
	}
	msgs := []string{`{"role":"user","content":"read the files"}`}
	var trail []Mark
	for i := 0; i < 5; i++ {
		kept := len(msgs)
		if i == 0 {
			kept = 0
		}
		msgs = append(msgs, turn(i)...)
		body := `{"max_tokens":10,"messages":[` + strings.Join(msgs, ",") + `],"system":"s","tools":[{"name":"read"}]}`
		trail = checkAgainstWhole(t, body, trail, kept)
	}
}

func TestExtractNewHistory_ResponsesAPI(t *testing.T) {
	items := []string{`{"role":"user","content":"run it"}`}
	var trail []Mark
	for i := 0; i < 5; i++ {
		kept := len(items)
		if i == 0 {
			kept = 0
		}
		items = append(items,
			fmt.Sprintf(`{"type":"function_call","call_id":"f%d","name":"run","arguments":"{\"n\":%d}"}`, i, i),
			fmt.Sprintf(`{"type":"function_call_output","call_id":"f%d","output":"done %d"}`, i, i),
			`"a bare string"`)
		body := `{"model":"m","input":[` + strings.Join(items, ",") + `]}`
		trail = checkAgainstWhole(t, body, trail, kept)
	}
}

// A message that is no longer what it was is read again, with everything
// after it, and nothing before it is.
func TestExtractNewHistory_ChangedMessageIsReadAgain(t *testing.T) {
	msgs := chatTurns(4)
	trail := checkAgainstWhole(t, chatBody(msgs), nil, 0)

	// The marker a client moves from message to message changes the
	// bytes of an old message and nothing of what it says.
	changed := append([]string(nil), msgs...)
	changed[5] = strings.Replace(changed[5], `"role":"tool"`, `"role":"tool","cache_control":{"type":"ephemeral"}`, 1)
	checkAgainstWhole(t, chatBody(changed), trail, 5)

	// A client that dropped its first messages shares nothing with the trail.
	checkAgainstWhole(t, chatBody(msgs[4:]), trail, 0)

	// A conversation cut short keeps what is left of it.
	checkAgainstWhole(t, chatBody(msgs[:6]), trail, 6)

	// White space between messages is part of what is compared.
	spaced := strings.Replace(chatBody(msgs), " ,\n ", ",", 3)
	checkAgainstWhole(t, spaced, trail, 1)
}

// The trail that covers most of a conversation is the one that is used.
func TestExtractNewHistory_PicksTheLongestTrail(t *testing.T) {
	a := chatTurns(3)
	b := append(chatTurns(1), `{"role":"user","content":"something else"}`)
	trailA := checkAgainstWhole(t, chatBody(a), nil, 0)
	trailB := checkAgainstWhole(t, chatBody(b), nil, 0)

	nh, ok := ExtractNewHistory([]byte(chatBody(append(b, `{"role":"user","content":"go on"}`))), trailA, trailB)
	if !ok || nh.Trail != 1 || nh.Kept != len(trailB) || len(nh.Marks) != 1 {
		t.Fatalf("ok=%v trail=%d kept=%d new=%d", ok, nh.Trail, nh.Kept, len(nh.Marks))
	}
	nh, ok = ExtractNewHistory([]byte(`{"messages":[{"role":"user","content":"new"}]}`), trailA, trailB)
	if !ok || nh.Trail != -1 || nh.Kept != 0 {
		t.Fatalf("an unrelated conversation matched a trail: ok=%v trail=%d kept=%d", ok, nh.Trail, nh.Kept)
	}
}

// Bodies that could be read in two ways, or that break off, are left to
// ExtractHistory.
func TestExtractNewHistory_LeavesTheUnusualToTheWholeRead(t *testing.T) {
	for name, body := range map[string]string{
		"messages twice":      `{"messages":[],"messages":[{"role":"user","content":"x"}]}`,
		"tools twice":         `{"messages":[],"tools":[],"tools":[]}`,
		"another spelling":    `{"Messages":[{"role":"user","content":"x"}]}`,
		"long s":              `{"meſſages":[]}`,
		"both lists":          `{"messages":[],"input":[]}`,
		"not an object":       `[{"messages":[]}]`,
		"breaks off":          `{"messages":[{"role":"user","content":"x"}`,
		"breaks off in text":  `{"messages":[{"role":"user","content":"x`,
		"something after it":  `{"messages":[]} x`,
		"comma at the end":    `{"messages":[{"role":"user"},]}`,
		"no comma":            `{"messages":[{"role":"user"}{"role":"user"}]}`,
		"message is not JSON": `{"messages":[{"role":"user",}]}`,
		"item is not JSON":    `{"input":[{"type":"function_call",}]}`,
		"empty":               ``,
	} {
		if nh, ok := ExtractNewHistory([]byte(body)); ok {
			t.Errorf("%s: read along a trail: %+v", name, nh)
		}
	}

	// These are ordinary enough.
	for name, body := range map[string]string{
		"a key written with escapes": `{"m\u0065ssages":[{"role":"assistant","tool_calls":[{"id":"c","function":{"name":"n","arguments":"{}"}}]}]}`,
		"input as text":              `{"messages":[{"role":"user","content":"x"}],"input":"text"}`,
		"messages of another type":   `{"messages":"nope","input":[{"type":"function_call","call_id":"f","name":"n","arguments":"{}"}]}`,
		"no conversation":            `{"model":"m"}`,
		"empty object":               ` { } `,
		"empty list":                 `{"messages":[ ]}`,
	} {
		checkAgainstWhole(t, body, nil, 0)
		_ = name
	}
}

func TestTopLevel(t *testing.T) {
	body := []byte(` {"a":{"stream":false,"x":[1,2,{"y":"]}"}]}, "stream" : true ,"s":"q\"uote\\","n":-1.5e3,"str\u0065am2":null} `)
	for key, want := range map[string]string{"stream": "true", "s": `"q\"uote\\"`, "n": "-1.5e3", "stream2": "null", "a": `{"stream":false,"x":[1,2,{"y":"]}"}]}`} {
		if got, ok := TopLevel(body, key); !ok || string(got) != want {
			t.Errorf("%s = %s (%v), want %s", key, got, ok, want)
		}
	}
	if _, ok := TopLevel(body, "x"); ok {
		t.Error("a key inside another value counted as a top-level one")
	}
	if got, _ := TopLevel([]byte(`{"stream":false,"stream":true}`), "stream"); string(got) != "true" {
		t.Errorf("a repeated key = %s, want its last value", got)
	}
	for _, bad := range []string{``, `[]`, `{"stream":true`, `{"stream":true} x`, `{"stream" true}`, `{stream:true}`, `{"a":1,}`} {
		if got, ok := TopLevel([]byte(bad), "stream"); ok {
			t.Errorf("%q: got %s", bad, got)
		}
	}
}

// Stepping over a value must end where encoding/json says the value ends.
func FuzzSkipValue(f *testing.F) {
	for _, s := range []string{`{"a":[1,"]",{"b":"\\\""}],"c":null}`, `"x\\"`, `[[[]]]`, `-0.5e+7`, `true`, `{"a":"\u005c"}`} {
		f.Add([]byte(s))
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		i := skipSpace(data, 0)
		end := skipValue(data, i)
		if !json.Valid(data) {
			return
		}
		if end < 0 || skipSpace(data, end) != len(data) {
			t.Fatalf("valid JSON %q: value ends at %d", data, end)
		}
	})
}

// Whatever the body, reading along a trail gives what a whole read gives.
func FuzzExtractNewHistory(f *testing.F) {
	f.Add([]byte(chatBody(chatTurns(3))), uint8(3))
	f.Add([]byte(`{"input":[{"type":"function_call","call_id":"c","name":"n","arguments":"{}"},{"type":"function_call_output","call_id":"c","output":"o"}]}`), uint8(1))
	f.Add([]byte(`{"messages":[{"role":"user","content":[{"type":"tool_result","tool_use_id":"t","content":"x"}]},{"role":"assistant","content":[{"type":"tool_use","id":"t2","name":"n","input":{}}]}],"tools":null}`), uint8(1))
	f.Add([]byte(`{"messages":"nope","input":7}`), uint8(0))
	f.Add([]byte(`{"functions":[{"name":"f"}],"messages":[{"role":"assistant","function_call":{"name":"f","arguments":"{}"}},{"role":"function","content":"r"}]}`), uint8(1))
	f.Fuzz(func(t *testing.T, body []byte, cut uint8) {
		whole, err := ExtractHistory(body)
		nh, ok := ExtractNewHistory(body)
		if !ok {
			return
		}
		if nh.Kept != 0 || nh.Trail != -1 {
			t.Fatalf("kept %d of trail %d with no trail given", nh.Kept, nh.Trail)
		}
		all := nh.History.Results()
		if err == nil {
			calls, results := newPart(whole, 0)
			if !reflect.DeepEqual(nh.History.Calls, calls) || !reflect.DeepEqual(all, results) {
				t.Fatalf("read without a trail:\n got %+v %+v\nwant %+v %+v", nh.History.Calls, all, calls, results)
			}
			if !bytes.Equal(nh.History.Tools, whole.Tools) || !bytes.Equal(nh.History.Functions, whole.Functions) {
				t.Fatalf("tools = %q / %q, want %q / %q", nh.History.Tools, nh.History.Functions, whole.Tools, whole.Functions)
			}
		}

		// The same body along the first k marks of its own trail.
		if len(nh.Marks) == 0 {
			return
		}
		k := int(cut) % (len(nh.Marks) + 1)
		again, ok := ExtractNewHistory(body, nh.Marks[:k])
		if !ok || again.Kept != k {
			t.Fatalf("along its own trail: ok=%v kept=%d, want %d", ok, again.Kept, k)
		}
		if !reflect.DeepEqual(again.Marks, nh.Marks[k:]) && len(again.Marks)+len(nh.Marks[k:]) > 0 {
			t.Fatalf("marks after %d:\n got %+v\nwant %+v", k, again.Marks, nh.Marks[k:])
		}
		before := 0
		if k > 0 {
			before = int(nh.Marks[k-1].Items)
		}
		var calls []ToolCall
		for _, c := range nh.History.Calls {
			if c.Seq > before {
				calls = append(calls, c)
			}
		}
		var results []ToolResult
		for _, r := range all {
			if r.Seq > before {
				results = append(results, r)
			}
		}
		if !reflect.DeepEqual(again.History.Calls, calls) || !reflect.DeepEqual(again.History.Results(), results) {
			t.Fatalf("after %d items:\n got %+v %+v\nwant %+v %+v", before, again.History.Calls, again.History.Results(), calls, results)
		}
	})
}

// The same bytes mean something else in an "input" list than in
// "messages": a trail made from one does not cover the other.
func TestExtractNewHistory_ListUnderAnotherKeyIsReadAgain(t *testing.T) {
	item := `{"type":"function_call","call_id":"f","name":"run","arguments":"{}"}`
	trail := checkAgainstWhole(t, `{"messages":[`+item+`]}`, nil, 0)
	checkAgainstWhole(t, `{"input":[`+item+`]}`, trail, 0)
	trail = checkAgainstWhole(t, `{"input":[`+item+`]}`, nil, 0)
	checkAgainstWhole(t, `{"input":[`+item+`,`+item+`]}`, trail, 1)
	checkAgainstWhole(t, `{"messages":[`+item+`]}`, trail, 0)
}
