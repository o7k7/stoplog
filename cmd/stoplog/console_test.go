package main

import (
	"reflect"
	"strings"
	"testing"

	"github.com/o7k7/stoplog/detect"
)

func TestConsoleAddr(t *testing.T) {
	for value, want := range map[string]string{
		"":             defaultConsoleAddr,
		"off":          "",
		"OFF":          "",
		"none":         "",
		":8889":        ":8889",
		" 0.0.0.0:99 ": "0.0.0.0:99",
	} {
		t.Setenv("CONSOLE_ADDR", value)
		if got := consoleAddr(); got != want {
			t.Errorf("CONSOLE_ADDR=%q: address %q, want %q", value, got, want)
		}
	}
}

func TestDescribeConsole_WarnsWhenReachableFromElsewhere(t *testing.T) {
	local := describeConsole("127.0.0.1:8889", "127.0.0.1:8889")
	if !strings.Contains(local, "http://127.0.0.1:8889") || strings.Contains(local, "no login") {
		t.Errorf("local console: %q", local)
	}
	open := describeConsole("[::]:8889", ":8889")
	if !strings.Contains(open, "http://localhost:8889") || !strings.Contains(open, "no login") {
		t.Errorf("console on every interface: %q", open)
	}
}

func TestKnownLabels(t *testing.T) {
	t.Setenv("TOOL_LABELS", "send_email:sends,private,made_up;fetch:outside")
	p := detect.LoadPolicy()
	if got, want := knownLabels(p, "send_email"), []string{"private", "sends"}; !reflect.DeepEqual(got, want) {
		t.Errorf("labels of send_email = %v, want %v", got, want)
	}
	if got := knownLabels(p, "unknown_tool"); got != nil {
		t.Errorf("labels of a tool without any = %v", got)
	}
}
