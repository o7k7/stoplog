package detect

import (
	"encoding/json"
	"testing"
)

func TestToolLabels_LoadAndRoundTrip(t *testing.T) {
	t.Setenv("TOOL_LABELS", " fetch_page:outside ; gmail:outside, private,sends;broken;:sends")
	t.Setenv("ALLOWED_AFTER_OUTSIDE", "reply_email, save_draft")
	p := LoadPolicy()

	raw, err := json.Marshal(p.ToDTO())
	if err != nil {
		t.Fatal(err)
	}
	var dto PolicyDTO
	if err := json.Unmarshal(raw, &dto); err != nil {
		t.Fatal(err)
	}

	for name, policy := range map[string]Policy{"environment": p, "after a round trip": dto.ToPolicy()} {
		if len(policy.ToolLabels) != 2 {
			t.Errorf("%s: labels for %d tools, want 2: %v", name, len(policy.ToolLabels), policy.ToolLabels)
		}
		for _, l := range []string{LabelOutside, LabelPrivate, LabelSends} {
			if !policy.HasLabel("gmail", l) {
				t.Errorf("%s: gmail lost the label %s", name, l)
			}
		}
		if _, ok := policy.AllowedAfterOutside["save_draft"]; !ok || len(policy.AllowedAfterOutside) != 2 {
			t.Errorf("%s: allowed after outside content: %v", name, policy.AllowedAfterOutside)
		}
		if policy.HasLabel("gmail", LabelChanges) || policy.HasLabel("fetch_page", LabelSends) || policy.HasLabel("send_email", LabelSends) {
			t.Errorf("%s: a label nobody declared", name)
		}
	}
}

// A control plane that predates labels refuses fields it doesn't know, so
// a policy without labels must not mention them.
func TestToolLabels_LeftOutWhenUnset(t *testing.T) {
	raw, err := json.Marshal(DefaultPolicy().ToDTO())
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]any
	if err := json.Unmarshal(raw, &fields); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"tool_labels", "allowed_after_outside"} {
		if _, ok := fields[name]; ok {
			t.Errorf("%s in %s", name, raw)
		}
	}
}

func TestToolLabels_SpacesAroundAToolNameAreNotPartOfIt(t *testing.T) {
	labels := ParseToolLabels(" gmail : outside ;send_email :sends")
	p := Policy{ToolLabels: labels}
	if len(labels) != 2 || !p.HasLabel("gmail", LabelOutside) || !p.HasLabel("send_email", LabelSends) {
		t.Errorf("labels: %v", labels)
	}
}

func TestSplitToolLabels_KeepsEntriesThatCannotBeRead(t *testing.T) {
	got := SplitToolLabels(" fetch_page:outside ;; send_email=sends ; :sends;")
	want := []string{"fetch_page:outside", "send_email=sends", ":sends"}
	if len(got) != len(want) {
		t.Fatalf("entries: %q, want %q", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("entry %d: %q, want %q", i, got[i], want[i])
		}
	}
}

// The words a blocked agent's user gets: what was found, on which tool and
// the detail, without the session id and the severity of the log line.
func TestFindingsError_Notice(t *testing.T) {
	e := &FindingsError{Findings: []Finding{
		{Type: CallLimitExceeded, Severity: SeverityHigh, Tool: "send_email", SessionID: "s-1", Detail: "call 6 to send_email in this session; the limit is 5"},
		{Type: "token_budget_exceeded", Severity: SeverityHigh, SessionID: "s-1"},
	}}
	want := "call limit exceeded on send_email (call 6 to send_email in this session; the limit is 5); token budget exceeded"
	if got := e.Notice(); got != want {
		t.Errorf("notice %q, want %q", got, want)
	}
}
