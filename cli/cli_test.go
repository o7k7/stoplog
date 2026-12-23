package cli

import (
	"strings"
	"testing"

	"github.com/o7k7/stoplog/detect"
	"github.com/o7k7/stoplog/transport"
)

// ownDetection is a build's own detection. It finds nothing and counts
// the tool calls it is shown.
type ownDetection struct{ seen int }

func (o *ownDetection) CheckRequest(ctx detect.CheckContext, _ []transport.ToolResult, calls []transport.ToolCall) ([]detect.Finding, []byte) {
	o.seen += len(calls)
	return nil, nil
}

func TestBuild_NameAndVersion(t *testing.T) {
	plain := Build{Version: "v1.2.3"}
	if plain.name() != "stoplog" || plain.version() != "v1.2.3" {
		t.Errorf("open-source build: %q %q", plain.name(), plain.version())
	}
	if !strings.Contains(plain.usage(), "\n  stoplog test ") || strings.Contains(plain.usage(), "{cmd}") {
		t.Errorf("usage: %s", plain.usage())
	}

	other := Build{Name: "sidecar-pro", Edition: "Pro", Version: "v1.2.3"}
	if other.name() != "sidecar-pro" || other.version() != "v1.2.3 (Pro)" {
		t.Errorf("another build: %q %q", other.name(), other.version())
	}
	if u := other.usage(); !strings.Contains(u, "\n  sidecar-pro verify ") || strings.Contains(u, "\n  stoplog ") {
		t.Errorf("usage: %s", u)
	}
	// Without a version of its own, a build says the module's. In a test
	// binary that is not a release.
	if v := (Build{}).version(); v == "" || strings.Contains(v, "(") {
		t.Errorf("version of a build without one: %q", v)
	}
}

// Settings that only a build's own detection acts on do nothing in the
// open-source build, and the test command says so. A build that does act
// on them is not told that, and its own finding types are known.
func TestSelfTest_ABuildWithItsOwnDetection(t *testing.T) {
	env := map[string]string{
		"AGENT_ROLE_GRANTS": "worker:read_file",
		"STRIP_INJECTION":   "true",
		"FAIL_CLOSED_TYPES": "indirect_prompt_injection",
	}

	code, out := runTest(t, env)
	for _, want := range []string{"AGENT_ROLE_GRANTS is set, but this build does not check roles", "STRIP_INJECTION is on, but this build does not detect",
		`FAIL_CLOSED_TYPES lists "indirect_prompt_injection", but no check in this build reports that`} {
		if !strings.Contains(out, want) {
			t.Errorf("the open-source build should say %q:\n%s", want, out)
		}
	}
	if code != 1 {
		t.Errorf("exit code %d, want 1", code)
	}

	own := &ownDetection{}
	build = Build{Name: "sidecar-pro", Edition: "Pro", Tier2: own,
		Findings: []string{"indirect_prompt_injection"}, Settings: []string{"AGENT_ROLE_GRANTS", "STRIP_INJECTION"}}
	defer func() { build = Build{} }()
	code, out = runTest(t, env)
	if code != 0 || strings.Contains(out, "this build") {
		t.Errorf("exit code %d, want 0 and nothing called useless:\n%s", code, out)
	}
	// The fake calls went through the build's own detection too, and the
	// report says that they don't try to set it off.
	if own.seen == 0 {
		t.Error("the build's own detection was not part of the test")
	}
	if !strings.Contains(out, "This build's own detection (indirect_prompt_injection) took part") {
		t.Errorf("the report does not say what it left untried:\n%s", out)
	}
	// A setting the build did not claim is still called out.
	env["ALLOWED_AFTER_OUTSIDE"] = "reply_email"
	if code, out = runTest(t, env); code != 1 || !strings.Contains(out, "ALLOWED_AFTER_OUTSIDE is set") {
		t.Errorf("exit code %d:\n%s", code, out)
	}
}

func TestVerify_NamesTheCommand(t *testing.T) {
	t.Setenv("RECORD_DIR", "")
	var out strings.Builder
	if code := verifyCommand(&out, Build{Name: "sidecar-pro"}, nil); code != 2 || !strings.Contains(out.String(), "sidecar-pro verify <directory>") {
		t.Errorf("code %d: %s", code, out.String())
	}
}
