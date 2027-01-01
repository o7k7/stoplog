package cli

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/o7k7/stoplog/detect"
)

// everySetting is each environment variable the command reads, so a test
// starts from nothing whatever the shell running it has set.
var everySetting = []string{
	"TOOL_ALLOWLIST", "ALLOWED_DOMAINS", "TOKEN_BUDGET", "LOOP_THRESHOLD", "MAX_FANOUT",
	"AGENT_ROLE_GRANTS", "FAIL_CLOSED_TYPES", "STRIP_INJECTION", "CUSTOM_ARG_PATTERNS",
	"SHELL_TOOLS", "TOOL_LABELS", "ALLOWED_AFTER_OUTSIDE", "CALL_LIMITS", "NO_REPEAT", "CONTROLPLANE_URL", "CONTROLPLANE_API_KEY", "EVENTS_FILE", "UPSTREAM_URL",
	"WATCH_TOOL_DEFINITIONS", "USER_TOKEN_BUDGET", "REREAD_HISTORY",
}

const everyBlock = "unauthorized_tool,shell_metacharacters,path_traversal,suspicious_url," +
	"recursive_loop,token_budget_exceeded,subagent_fanout_explosion"

// build is the build the tests run the command as: the open-source one
// unless a test sets another.
var build Build

func runTest(t *testing.T, env map[string]string) (code int, out string) {
	t.Helper()
	for _, name := range everySetting {
		t.Setenv(name, env[name])
	}
	var b bytes.Buffer
	code = testCommand(&b, build)
	return code, b.String()
}

// wantLine checks that one line of the report has both the label and the
// finding type.
func wantLine(t *testing.T, out, label, finding string) {
	t.Helper()
	for line := range strings.Lines(out) {
		if f := strings.Fields(line); len(f) > 0 && f[0] == label && strings.Contains(line, finding) {
			return
		}
	}
	t.Errorf("no %s line for %s in:\n%s", label, finding, out)
}

func TestSelfTest_DefaultsOnlyLog(t *testing.T) {
	code, out := runTest(t, nil)
	if code != 0 {
		t.Errorf("exit code %d, want 0: logging only is the documented default\n%s", code, out)
	}
	wantLine(t, out, "ok", "normal tool call")
	wantLine(t, out, "OFF", "unauthorized_tool")
	for _, f := range strings.Split(everyBlock, ",")[1:] {
		wantLine(t, out, "LOGGED", f)
	}
}

func TestSelfTest_EverythingBlocked(t *testing.T) {
	for name, extra := range map[string]map[string]string{
		"plain tool":    {"TOOL_ALLOWLIST": "read_file,http_get"},
		"command tool":  {"TOOL_ALLOWLIST": "bash"},
		"domain list":   {"TOOL_ALLOWLIST": "read_file", "ALLOWED_DOMAINS": "api.example.com"},
		"small limits":  {"TOOL_ALLOWLIST": "read_file", "TOKEN_BUDGET": "1", "LOOP_THRESHOLD": "2", "MAX_FANOUT": "1"},
		"other wording": {"TOOL_ALLOWLIST": " read_file , http_get "},
	} {
		t.Run(name, func(t *testing.T) {
			extra["FAIL_CLOSED_TYPES"] = everyBlock
			code, out := runTest(t, extra)
			if code != 0 {
				t.Errorf("exit code %d, want 0\n%s", code, out)
			}
			wantLine(t, out, "ok", "normal tool call")
			for f := range strings.SplitSeq(everyBlock, ",") {
				wantLine(t, out, "BLOCKED", f)
			}
		})
	}
}

// A setting that doesn't do what it says is what the command exists to
// find: each of these must be named, with exit code 1.
func TestSelfTest_SettingsThatDoNotHold(t *testing.T) {
	for name, tc := range map[string]struct {
		env  map[string]string
		want string
	}{
		"misspelled type":           {map[string]string{"FAIL_CLOSED_TYPES": "unauthorised_tool"}, `"unauthorised_tool"`},
		"blocking without a list":   {map[string]string{"FAIL_CLOSED_TYPES": "unauthorized_tool"}, "unauthorized_tool is set to block, but the check is off"},
		"blocking a disabled limit": {map[string]string{"FAIL_CLOSED_TYPES": "token_budget_exceeded", "TOKEN_BUDGET": "0"}, "TOKEN_BUDGET is 0"},
		"loop limit out of reach":   {map[string]string{"LOOP_THRESHOLD": "50"}, "LOOP_THRESHOLD is 50, but only the last 20 calls are counted"},
		"roles":                     {map[string]string{"AGENT_ROLE_GRANTS": "worker:read_file"}, "AGENT_ROLE_GRANTS"},
		"labels":                    {map[string]string{"TOOL_LABELS": "send_email:sends"}, "no check in this build uses labels"},
		"misspelled label":          {map[string]string{"TOOL_LABELS": "send_email:sends,send"}, `send_email the label "send"`},
		"broken label entry":        {map[string]string{"TOOL_LABELS": "send_email=sends;fetch_page:outside"}, "TOOL_LABELS: send_email=sends could not be read"},
		"exceptions":                {map[string]string{"ALLOWED_AFTER_OUTSIDE": "reply_email"}, "ALLOWED_AFTER_OUTSIDE"},
		"limit on an unknown label": {map[string]string{"CALL_LIMITS": "@change:5"}, `CALL_LIMITS names the label "change"`},
		"limit on an unused label":  {map[string]string{"CALL_LIMITS": "@changes:5", "TOOL_LABELS": "send_email:sends"}, `gives no tool that label`},
		"no repeat, unknown label":  {map[string]string{"NO_REPEAT": "@change"}, `NO_REPEAT names the label "change"`},
		"no repeat, unused label":   {map[string]string{"NO_REPEAT": "@changes", "TOOL_LABELS": "send_email:sends"}, `NO_REPEAT is set for tools labelled "changes", but TOOL_LABELS gives no tool that label`},
		"no repeat of anything":     {map[string]string{"NO_REPEAT": "*,pay"}, "NO_REPEAT: * can't be used"},
		"broken limit":              {map[string]string{"CALL_LIMITS": "send_email:5;pay:0;oops"}, "CALL_LIMITS: pay:0, oops could not be read"},
		"strip injection":           {map[string]string{"STRIP_INJECTION": "true"}, "STRIP_INJECTION"},
		"broken pattern":            {map[string]string{"CUSTOM_ARG_PATTERNS": "ok:high:abc;broken:high:("}, "1 of 2 entries"},
		"everything blocked": {map[string]string{
			"CUSTOM_ARG_PATTERNS": "any:high:.", "FAIL_CLOSED_TYPES": "any"}, "An ordinary tool call was blocked"},
		"control plane down": {map[string]string{"CONTROLPLANE_URL": "http://127.0.0.1:1"}, "control plane's policy could not be read"},
	} {
		t.Run(name, func(t *testing.T) {
			code, out := runTest(t, tc.env)
			if code != 1 || !strings.Contains(out, tc.want) {
				t.Errorf("exit code %d, want 1 and a mention of %q\n%s", code, tc.want, out)
			}
		})
	}
}

func TestSelfTest_SuggestionLeavesOutUnknownTypes(t *testing.T) {
	_, out := runTest(t, map[string]string{"FAIL_CLOSED_TYPES": "path_traversal,unauthorised_tool"})
	for line := range strings.Lines(out) {
		if strings.Contains(line, "FAIL_CLOSED_TYPES=") {
			if strings.Contains(line, "unauthorised_tool") || strings.Count(line, "path_traversal") != 1 {
				t.Errorf("suggested %q", line)
			}
			return
		}
	}
	t.Errorf("no suggestion in:\n%s", out)
}

func TestSelfTest_UsesControlPlanePolicy(t *testing.T) {
	var posts atomic.Int64
	cp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			posts.Add(1)
			return
		}
		if r.URL.Path != "/v1/policy" || r.Header.Get("Authorization") != "Bearer k" {
			t.Errorf("unexpected request: %s %s", r.Method, r.URL)
		}
		io.WriteString(w, `{"allowed_tools":["search"],"token_budget":10,"loop_threshold":3,"max_fanout":2,"fail_closed_types":["unauthorized_tool"]}`)
	}))
	defer cp.Close()

	code, out := runTest(t, map[string]string{"CONTROLPLANE_URL": cp.URL, "CONTROLPLANE_API_KEY": "k", "TOOL_ALLOWLIST": "", "FAIL_CLOSED_TYPES": "not_a_type"})
	if code != 0 {
		t.Errorf("exit code %d, want 0\n%s", code, out)
	}
	wantLine(t, out, "BLOCKED", "unauthorized_tool")
	if n := posts.Load(); n != 0 {
		t.Errorf("%d made-up events were sent to the control plane", n)
	}
}

// A control plane without a saved policy is a normal new install: the proxy
// runs on the environment settings then, and so does the test. Any other 404
// means the address is wrong.
func TestSelfTest_ControlPlaneWithoutAPolicy(t *testing.T) {
	for body, wantCode := range map[string]int{"no policy set": 0, "404 page not found": 1} {
		t.Run(body, func(t *testing.T) {
			cp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				http.Error(w, body, http.StatusNotFound)
			}))
			defer cp.Close()
			code, out := runTest(t, map[string]string{"CONTROLPLANE_URL": cp.URL, "TOOL_ALLOWLIST": "search", "FAIL_CLOSED_TYPES": "unauthorized_tool"})
			if code != wantCode {
				t.Errorf("exit code %d, want %d\n%s", code, wantCode, out)
			}
			wantLine(t, out, "BLOCKED", "unauthorized_tool")
			if told := strings.Contains(out, "no policy saved yet"); told != (wantCode == 0) {
				t.Errorf("says no policy is saved: %v\n%s", told, out)
			}
		})
	}
}

// The made-up findings must not look like real ones anywhere, and the real
// provider must not be contacted.
func TestSelfTest_LeavesNoTrace(t *testing.T) {
	var hits atomic.Int64
	provider := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { hits.Add(1) }))
	defer provider.Close()
	events := filepath.Join(t.TempDir(), "events.jsonl")

	runTest(t, map[string]string{"UPSTREAM_URL": provider.URL, "EVENTS_FILE": events})
	if n := hits.Load(); n != 0 {
		t.Errorf("the provider got %d requests", n)
	}
	if _, err := os.Stat(events); !os.IsNotExist(err) {
		t.Errorf("events file was touched: %v", err)
	}
}

// If the proxy let a call through that is set to block, the report has to
// say so.
func TestSettingProblems_BlockThatDoesNotHold(t *testing.T) {
	policy := detect.Policy{FailClosedTypes: map[string]struct{}{"path_traversal": {}}}
	got := settingProblems(policy, []testResult{{name: "x", finding: "path_traversal", outcome: logged}}, Build{})
	if len(got) != 1 || !strings.Contains(got[0], "the call went through") {
		t.Errorf("got %q", got)
	}
}

func TestSelfTest_CallLimits(t *testing.T) {
	// Off by default, and the label problem goes away once a limit uses one.
	_, out := runTest(t, nil)
	wantLine(t, out, "OFF", detect.CallLimitExceeded)

	code, out := runTest(t, map[string]string{"CALL_LIMITS": "@sends:3;*:50", "TOOL_LABELS": "send_email:sends"})
	if code != 0 {
		t.Errorf("exit code %d, want 0\n%s", code, out)
	}
	wantLine(t, out, "LOGGED", detect.CallLimitExceeded)
	if strings.Contains(out, "uses labels") {
		t.Errorf("labels are used by a limit, but the report says they are not:\n%s", out)
	}

	// Blocking is tried on the provider's answer, plain and streamed.
	for limits, labels := range map[string]string{"send_email:2": "", "@sends:2": "send_email:sends", "*:2": ""} {
		code, out = runTest(t, map[string]string{
			"CALL_LIMITS": limits, "TOOL_LABELS": labels, "FAIL_CLOSED_TYPES": detect.CallLimitExceeded})
		if code != 0 {
			t.Errorf("%s: exit code %d, want 0\n%s", limits, code, out)
		}
		wantLine(t, out, "BLOCKED", detect.CallLimitExceeded)
		wantLine(t, out, "ok", "normal tool call")
	}

	// A limit too far away to reach is said to be skipped, not missed.
	code, out = runTest(t, map[string]string{"CALL_LIMITS": "*:5000"})
	if code != 0 {
		t.Errorf("exit code %d, want 0\n%s", code, out)
	}
	wantLine(t, out, "SKIPPED", detect.CallLimitExceeded)

	// A limit on a tool the allowlist refuses can't be reached either.
	_, out = runTest(t, map[string]string{"CALL_LIMITS": "pay:2", "TOOL_ALLOWLIST": "read_file"})
	wantLine(t, out, "SKIPPED", "no limit covers a tool that is allowed")
}

func TestSelfTest_NoRepeat(t *testing.T) {
	_, defaults := runTest(t, nil)
	wantLine(t, defaults, "OFF", detect.RepeatedAction)

	for targets, labels := range map[string]string{"create_refund": "", "@changes": "create_refund:changes"} {
		for block, want := range map[string]string{"": "LOGGED", detect.RepeatedAction: "BLOCKED"} {
			code, out := runTest(t, map[string]string{"NO_REPEAT": targets, "TOOL_LABELS": labels, "FAIL_CLOSED_TYPES": block})
			if code != 0 {
				t.Errorf("%s, blocking %q: exit code %d, want 0\n%s", targets, block, code, out)
			}
			wantLine(t, out, want, detect.RepeatedAction)
			wantLine(t, out, "ok", "normal tool call")
		}
	}

	// A loop check that blocks refuses the request after the repeat. The
	// agent has made both calls by then, so that is not a block.
	_, out := runTest(t, map[string]string{"NO_REPEAT": "pay", "LOOP_THRESHOLD": "2", "FAIL_CLOSED_TYPES": "recursive_loop"})
	wantLine(t, out, "LOGGED", detect.RepeatedAction)

	// A tool the allowlist refuses can't be used to try it.
	_, out = runTest(t, map[string]string{"NO_REPEAT": "pay", "TOOL_ALLOWLIST": "read_file"})
	wantLine(t, out, "SKIPPED", "NO_REPEAT covers no tool that is allowed")

	// Set to block, but no tool is named.
	code, out := runTest(t, map[string]string{"FAIL_CLOSED_TYPES": detect.RepeatedAction})
	if code != 1 || !strings.Contains(out, "repeated_action is set to block, but the check is off: NO_REPEAT is empty") {
		t.Errorf("exit code %d\n%s", code, out)
	}
}

// What the proxy says at start about TOOL_LABELS: nothing when every entry
// was read, and each mistyped entry by name otherwise.
func TestMistypedLabels(t *testing.T) {
	for name, tc := range map[string]struct {
		labels string
		want   []string
	}{
		"unset":                    {"", nil},
		"well formed":              {" fetch_page:outside ; gmail : outside, private,sends ;", nil},
		"equals sign":              {"send_email=sends;fetch_page:outside", []string{"TOOL_LABELS: send_email=sends could not be read"}},
		"no tool":                  {":sends", []string{"TOOL_LABELS: :sends could not be read"}},
		"no label":                 {"send_email:;fetch_page: ,", []string{"TOOL_LABELS: send_email:, fetch_page: , could not be read"}},
		"misspelled label":         {"send_email:send", []string{`gives send_email the label "send", which no build knows`}},
		"comma between entries":    {"fetch_page:outside,send_email:sends", []string{`the label "send_email:sends"`, "separated by semicolons, not commas"}},
		"one broken, one unknown":  {"oops;send_email:mails", []string{"TOOL_LABELS: oops could not be read", `the label "mails"`}},
		"several broken, one line": {"a=b;c", []string{"TOOL_LABELS: a=b, c could not be read"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("TOOL_LABELS", tc.labels)
			got := mistypedLabels(detect.LoadPolicy())
			if len(tc.want) == 0 {
				if len(got) != 0 {
					t.Fatalf("warned about settings that are fine: %q", got)
				}
				return
			}
			all := strings.Join(got, "\n")
			for _, want := range tc.want {
				if !strings.Contains(all, want) {
					t.Errorf("warnings %q lack %q", got, want)
				}
			}
		})
	}
}

// A tool offered again with another description: noticed by default,
// refused when the settings say to block it, and not looked for when the
// check is turned off.
func TestSelfTest_ChangedToolDefinition(t *testing.T) {
	code, out := runTest(t, nil)
	wantLine(t, out, "LOGGED", detect.ToolDefinitionChanged)
	if code != 0 {
		t.Errorf("exit code %d\n%s", code, out)
	}

	code, out = runTest(t, map[string]string{"FAIL_CLOSED_TYPES": detect.ToolDefinitionChanged})
	wantLine(t, out, "BLOCKED", detect.ToolDefinitionChanged)
	if code != 0 {
		t.Errorf("exit code %d\n%s", code, out)
	}

	// Blocking a check that is off is a setting that does nothing.
	code, out = runTest(t, map[string]string{"WATCH_TOOL_DEFINITIONS": "false", "FAIL_CLOSED_TYPES": detect.ToolDefinitionChanged})
	wantLine(t, out, "OFF", detect.ToolDefinitionChanged)
	if code != 1 || !strings.Contains(out, "WATCH_TOOL_DEFINITIONS is false") {
		t.Errorf("exit code %d, want 1 and the reason\n%s", code, out)
	}
}

// One user using up a day's tokens: off without a budget, noticed with
// one, refused when the settings say to block it. A budget that is not a
// number is a setting that does nothing.
func TestSelfTest_UserTokenBudget(t *testing.T) {
	_, out := runTest(t, nil)
	wantLine(t, out, "OFF", detect.UserTokenBudgetExceeded)

	code, out := runTest(t, map[string]string{"USER_TOKEN_BUDGET": "5000"})
	wantLine(t, out, "LOGGED", detect.UserTokenBudgetExceeded)
	if code != 0 {
		t.Errorf("exit code %d\n%s", code, out)
	}

	code, out = runTest(t, map[string]string{"USER_TOKEN_BUDGET": "5000", "FAIL_CLOSED_TYPES": detect.UserTokenBudgetExceeded})
	wantLine(t, out, "BLOCKED", detect.UserTokenBudgetExceeded)
	if code != 0 {
		t.Errorf("exit code %d\n%s", code, out)
	}

	code, out = runTest(t, map[string]string{"USER_TOKEN_BUDGET": "lots"})
	if code != 1 || !strings.Contains(out, `USER_TOKEN_BUDGET is "lots"`) {
		t.Errorf("exit code %d, want 1 and the reason\n%s", code, out)
	}
}
