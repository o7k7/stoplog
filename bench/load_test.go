package main

import (
	"encoding/json"
	"testing"
)

func TestAgentBodiesAreJSON(t *testing.T) {
	for _, kind := range []string{kindText, kindTool, kindPlain} {
		a := newAgent(3, 4<<10, kind)
		prev := 0
		for i := 0; i < 3; i++ {
			b := a.next()
			var doc struct {
				Messages []json.RawMessage `json:"messages"`
				Tools    []json.RawMessage `json:"tools"`
				Model    string            `json:"model"`
			}
			if err := json.Unmarshal(b, &doc); err != nil {
				t.Fatalf("%s: %v\n%s", kind, err, b)
			}
			if len(doc.Tools) != 8 || doc.Model == "" || (prev != 0 && len(doc.Messages) != prev+2) {
				t.Fatalf("%s: %d tools, model %q, %d messages after %d", kind, len(doc.Tools), doc.Model, len(doc.Messages), prev)
			}
			prev = len(doc.Messages)
		}
	}
}
