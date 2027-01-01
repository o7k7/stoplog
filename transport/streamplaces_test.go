package transport

import (
	"strings"
	"testing"
)

// However a gateway gives ids to the events of a stream, they are about one
// call.
func TestStreamAssembler_ResponsesItemIDs(t *testing.T) {
	item := func(id, callID string) string {
		return `{"type":"function_call","id":"` + id + `","call_id":"` + callID + `","name":"create_refund","arguments":"{\"order\":\"A\"}"}`
	}
	for _, c := range []struct{ name, done, completed string }{
		{"usual", item("fc_1", "call_1"), item("fc_1", "call_1")},
		{"no item id", item("", "call_1"), item("", "call_1")},
		{"another item id in each event", item("fc_1", "call_1"), item("fc_2", "call_1")},
		{"no id at all", item("", ""), item("", "")},
	} {
		a := NewStreamAssembler(OpenAI)
		a.Feed("", []byte(`{"type":"response.output_item.done","output_index":1,"item":`+c.done+`}`))
		a.Feed("", []byte(`{"type":"response.completed","response":{"output":[{"type":"reasoning"},`+c.completed+`]}}`))
		calls, err := ExtractResponseToolCalls(OpenAI, a.ResponseBody())
		if err != nil || len(calls) != 1 {
			t.Errorf("%s: one call became %d: %v", c.name, len(calls), calls)
		}
	}
	// Two calls that share an id stay two.
	a := NewStreamAssembler(OpenAI)
	a.Feed("", []byte(`{"type":"response.completed","response":{"output":[`+item("", "call_0")+`,`+item("", "call_0")+`]}}`))
	if calls, _ := ExtractResponseToolCalls(OpenAI, a.ResponseBody()); len(calls) != 2 || calls[1].Variant {
		t.Errorf("two calls with one id became %+v", calls)
	}
}

// The body made from a stream says which entries are one call, and which
// of several alternative answers a call is in.
func TestStreamAssembler_VariantsAndChoices(t *testing.T) {
	for _, provider := range []Provider{OpenAI, Anthropic} {
		a := NewStreamAssembler(provider)
		a.Feed("", []byte(`{"type":"response.function_call_arguments.delta","item_id":"fc_1","output_index":0,"delta":"{\"a\":1}"}`))
		a.Feed("", []byte(`{"type":"response.output_item.done","output_index":0,"item":{"type":"function_call","id":"fc_1","call_id":"c1","name":"pay","arguments":"{ \"a\": 1 }"}}`))
		a.Feed("", []byte(`{"type":"response.output_item.done","output_index":1,"item":{"type":"function_call","id":"fc_2","call_id":"c2","name":"pay","arguments":"{}"}}`))
		calls, _ := ExtractResponseToolCalls(provider, a.ResponseBody())
		if len(calls) != 3 || calls[0].Variant || !calls[1].Variant || calls[2].Variant {
			t.Errorf("%s: %+v", provider, calls)
		}

		a = NewStreamAssembler(provider)
		for _, choice := range []string{"0", "1"} {
			a.Feed("", []byte(`{"choices":[{"index":`+choice+`,"delta":{"tool_calls":[{"index":0,"id":"c`+choice+`","function":{"name":"pay","arguments":"{}"}}]}}]}`))
		}
		calls, _ = ExtractResponseToolCalls(provider, a.ResponseBody())
		if len(calls) != 2 || calls[0].Choice != 0 || calls[1].Choice != 1 || calls[1].Variant {
			t.Errorf("%s: %+v", provider, calls)
		}
		if names := a.ToolNames(); len(names) != 2 || names[0] != "pay" {
			t.Errorf("names %q", names)
		}
	}
}

// A Responses stream states a call's arguments four times. They take
// memory once.
func TestStreamAssembler_Size(t *testing.T) {
	args := strings.Repeat("x", 10_000)
	item := `{"type":"function_call","id":"fc_1","call_id":"c1","name":"pay","arguments":"` + args + `"}`
	a := NewStreamAssembler(OpenAI)
	a.Feed("", []byte(`{"type":"response.function_call_arguments.delta","item_id":"fc_1","output_index":0,"delta":"`+args+`"}`))
	a.Feed("", []byte(`{"type":"response.function_call_arguments.done","item_id":"fc_1","output_index":0,"arguments":"`+args+`"}`))
	a.Feed("", []byte(`{"type":"response.output_item.done","output_index":0,"item":`+item+`}`))
	a.Feed("", []byte(`{"type":"response.completed","response":{"output":[`+item+`]}}`))
	if n := a.Size(); n < 10_000 || n > 11_000 {
		t.Errorf("a call with 10000 bytes of arguments has the size %d", n)
	}
	if a.Reset(); a.Size() != 0 {
		t.Errorf("size %d after a reset", a.Size())
	}
	a.Feed("", []byte(`{"type":"response.output_item.added","item":{"type":"function_call"}}`))
	if n := a.Size(); n < 200 {
		t.Errorf("an empty call has the size %d, and takes more memory than that", n)
	}
}
