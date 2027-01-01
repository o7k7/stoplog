package transport

import "testing"

// A custom tool's call says the same wherever it is read, or a call in an
// answer would not be known again in the history.
func TestChatCustomTool(t *testing.T) {
	const call = `{"id":"call_1","type":"custom","custom":{"name":"run_script","input":"cat ../../etc/passwd && echo \"<ok>\""}}`
	const want = `"cat ../../etc/passwd \u0026\u0026 echo \"\u003cok\u003e\""`

	answer, err := ExtractResponseToolCalls(OpenAI, []byte(`{"choices":[{"message":{"role":"assistant","tool_calls":[`+call+`]}}]}`))
	if err != nil {
		t.Fatal(err)
	}
	body := []byte(`{"messages":[{"role":"user","content":"go"},{"role":"assistant","tool_calls":[` + call + `]},{"role":"tool","tool_call_id":"call_1","content":"ok"}]}`)
	history, err := ExtractHistory(body)
	if err != nil {
		t.Fatal(err)
	}
	fresh, ok := ExtractNewHistory(body)
	if !ok {
		t.Fatal("the history can't be read in parts")
	}
	a := NewStreamAssembler(OpenAI)
	for _, ev := range []string{
		`{"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"call_1","type":"custom","custom":{"name":"run_script","input":""}}]}}]}`,
		`{"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"custom":{"input":"cat ../../etc/passwd "}}]}}]}`,
		`{"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"custom":{"input":"&& echo \"<ok>\""}}]}}]}`,
	} {
		if toolCall, _ := a.Feed("", []byte(ev)); !toolCall {
			t.Errorf("not taken for a tool call: %s", ev)
		}
	}
	streamed, _ := ExtractResponseToolCalls(OpenAI, a.ResponseBody())

	for where, calls := range map[string][]ToolCall{"answer": answer, "history": history.Calls, "new history": fresh.History.Calls, "stream": streamed} {
		if len(calls) != 1 || calls[0].ID != "call_1" || calls[0].Name != "run_script" || string(calls[0].Arguments) != want {
			t.Errorf("%s: %+v, arguments %s", where, calls, calls[0].Arguments)
		}
	}
}

// A function's call stays one whatever else its entry holds.
func TestChatCustomTool_NotTakenForOne(t *testing.T) {
	for _, call := range []string{
		`{"id":"c","type":"function","function":{"name":"pay","arguments":"{}"},"custom":{"name":"other","input":""}}`,
		`{"id":"c","type":"function","function":{"name":"pay","arguments":"{}"},"custom":null}`,
		`{"id":"c","function":{"name":"pay","arguments":"{}"}}`,
	} {
		answer, _ := ExtractResponseToolCalls(OpenAI, []byte(`{"choices":[{"message":{"tool_calls":[`+call+`]}}]}`))
		history, _ := ExtractHistory([]byte(`{"messages":[{"role":"assistant","tool_calls":[` + call + `]}]}`))
		for _, calls := range [][]ToolCall{answer, history.Calls} {
			if len(calls) != 1 || calls[0].Name != "pay" || string(calls[0].Arguments) != "{}" {
				t.Errorf("%s became %+v", call, calls)
			}
		}
	}
}
