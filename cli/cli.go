// Package cli is the Stoplog program: the proxy with everything around it
// (the record, the console, the control-plane poller) and its subcommands
// (test, verify, version, help), configured from the environment.
//
// It is a package, and not only cmd/stoplog's main, so that another build
// of Stoplog is the same program with something added: a build that
// brings its own detect.Tier2Detector calls Run with it and gets every
// setting, log line and subcommand of the open-source build.
package cli

import (
	"context"
	"fmt"
	"log"
	"net/http"
	"os"
	"runtime/debug"
	"slices"
	"strings"

	"github.com/o7k7/stoplog/console"
	"github.com/o7k7/stoplog/detect"
	"github.com/o7k7/stoplog/proxy"
	"github.com/o7k7/stoplog/record"
	"github.com/o7k7/stoplog/telemetry"
	"github.com/o7k7/stoplog/transport"
)

// modulePath is this module, to find its version in a build of another.
const modulePath = "github.com/o7k7/stoplog"

// Build says what one build of Stoplog is. The zero value is the
// open-source build.
type Build struct {
	// Name is the command's name, as its usage text and messages write
	// it. Empty means "stoplog".
	Name string
	// Edition is added to the version wherever it is shown, "Pro" for
	// example. Empty for the open-source build.
	Edition string
	// Version is the build's version. Empty means the version of the
	// Stoplog module this program was built with.
	Version string

	// Tier2 is the build's own detection behind the tier1 checks (see
	// detect.Tier2Detector). Nil for the open-source build.
	Tier2 detect.Tier2Detector
	// Findings are the finding types Tier2 can report, so that the test
	// subcommand knows them in FAIL_CLOSED_TYPES.
	Findings []string
	// Settings are the settings Tier2 acts on that the tier1 checks alone
	// ignore, by their environment names (AGENT_ROLE_GRANTS,
	// STRIP_INJECTION, TOOL_LABELS, ALLOWED_AFTER_OUTSIDE). The test
	// subcommand says of every other one that it does nothing.
	Settings []string
}

func (b Build) name() string {
	if b.Name != "" {
		return b.Name
	}
	return "stoplog"
}

// uses reports whether the build acts on a setting that tier1 ignores.
func (b Build) uses(setting string) bool {
	return slices.Contains(b.Settings, setting)
}

// version is what the build calls itself: "v0.9.0", or "v0.9.0 (Pro)".
func (b Build) version() string {
	v := b.Version
	if v == "" {
		v = moduleVersion()
	}
	if b.Edition != "" {
		v += " (" + b.Edition + ")"
	}
	return v
}

// moduleVersion is the version of the Stoplog module in this program, as
// the Go toolchain recorded it: the main module's when this is Stoplog's
// own command (a release build sets Build.Version instead, and "go install
// …@v0.9.0" records it here), a dependency's when another module's
// command was built with it.
func moduleVersion() string {
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return "dev"
	}
	v := info.Main.Version
	for _, dep := range info.Deps {
		if dep.Path == modulePath {
			v = dep.Version
		}
	}
	if v == "" || v == "(devel)" {
		return "dev"
	}
	return v
}

func (b Build) usage() string {
	return strings.ReplaceAll(usageText, "{cmd}", b.name())
}

const usageText = `Stoplog is a proxy that sits between an AI agent and its model provider,
checks every tool call against a policy, and forwards the traffic.

Usage:
  {cmd}            start the proxy
  {cmd} test       try fake bad calls against your settings and show what is blocked
  {cmd} verify     check that the record in RECORD_DIR has not been changed
  {cmd} version    print the version
  {cmd} help       print this text

Stoplog is configured with environment variables. The most common ones:
  SIDECAR_ADDR       address to listen on (default 127.0.0.1:8888)
  UPSTREAM_URL       provider to forward to (default https://api.openai.com)
  TOOL_ALLOWLIST     comma-separated tools the agent may call
  FAIL_CLOSED_TYPES  finding types that block the request instead of only reporting
  ON_BLOCK           what the agent gets on a block: "error" (default) or "message"
  TOKEN_BUDGET       tokens a session may use
  USER_TOKEN_BUDGET  tokens one end user (X-Stoplog-User) may use in a day
  EVENTS_FILE        file to append findings to, one JSON object per line
  RECORD_DIR         directory to keep the record of every agent action in
  CONSOLE_ADDR       address of the page that shows the record (default 127.0.0.1:8889, "off" for none)

Point your agent's OPENAI_BASE_URL or ANTHROPIC_BASE_URL at the listen address.
Full list of settings: https://github.com/o7k7/stoplog#configuration
`

// Run is the program's main: it runs the subcommand named in os.Args and
// exits, or starts the proxy and serves until the process ends.
func Run(b Build) {
	if len(os.Args) > 1 {
		switch os.Args[1] {
		case "version", "--version", "-v":
			fmt.Println(b.name(), b.version())
			return
		case "test":
			os.Exit(testCommand(os.Stdout, b))
		case "verify":
			os.Exit(verifyCommand(os.Stdout, b, os.Args[2:]))
		case "help", "--help", "-h":
			fmt.Print(b.usage())
			return
		default:
			fmt.Fprintf(os.Stderr, "%s: unknown argument %q\n\n%s", b.name(), os.Args[1], b.usage())
			os.Exit(2)
		}
	}

	cfg, err := proxy.LoadConfig()
	if err != nil {
		log.Fatalf("invalid config: %v", err)
	}

	envPolicy := detect.LoadPolicy()
	policy := detect.NewPolicyStore(envPolicy)
	provider := transport.DetectProvider(cfg.Upstream.Host)
	cost := detect.NewCostTracker()
	telemetryCfg := telemetry.LoadConfig()
	emitter := telemetry.NewEmitter(telemetryCfg)
	// Tier2 (injection, escalation, exfiltration and chain detection) is
	// nil in the open-source build, which runs the tier1 checks only.
	detector := detect.NewProxyDetector(policy, provider, cost, emitter, b.Tier2)
	detector.WatchToolDefinitions(watchToolDefinitions())
	detector.RereadHistory(rereadHistory())
	sink := detect.NewCostSink(cost, policy, emitter)

	// The record of what the agent did: always in memory, and in files
	// when RECORD_DIR is set.
	recordCfg := loadRecordConfig()
	recorder, err := record.New(recordCfg.Config)
	if err != nil {
		log.Fatalf("invalid config: %v", err)
	}
	detector.RecordTo(recorder, recordCfg.argumentValues)
	sink.RecordTo(recorder)

	// The token budget per end user and day. What the record's files say
	// each user has used today is counted again, so that a restart does
	// not hand every user a fresh budget.
	users := detect.NewUserBudget(userTokenBudget())
	for _, e := range recorder.Entries() {
		if e.Kind == record.KindModelCall && e.Tokens != nil {
			users.Add(e.User, e.Tokens.Total, e.Time)
		}
	}
	detector.LimitUsers(users)
	sink.LimitUsers(users)

	// A control-plane-edited policy (web console) overrides the env-loaded
	// one once fetched; a failed/absent fetch leaves env defaults in place.
	detect.PollPolicy(context.Background(), policy, telemetryCfg.Endpoint, telemetryCfg.APIKey)

	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		w.Write([]byte("ok"))
	})
	mux.Handle("/", proxy.New(cfg, detector, sink, detector))

	log.Printf("Stoplog %s listening on %s, forwarding to %s", b.version(), cfg.ListenAddr, cfg.Upstream)
	log.Print(recordCfg.describe())
	if !watchToolDefinitions() {
		log.Print("changed tool definitions are not looked for (WATCH_TOOL_DEFINITIONS=false)")
	}
	if rereadHistory() {
		log.Print("every request's whole conversation is read again (REREAD_HISTORY=true)")
	}
	if cfg.UserIDKey != "" {
		log.Print("end users are recorded as keyed hashes of the ids the agents send (USER_ID_KEY)")
	}
	if users.Limit() > 0 {
		log.Printf("each end user may use %d tokens a day (USER_TOKEN_BUDGET); a request without X-Stoplog-User counts for nobody", users.Limit())
	}
	for _, problem := range unreadableUserBudget() {
		log.Printf("warning: %s", problem)
	}
	if cfg.OnBlock == proxy.BlockWithMessage {
		log.Print("a block is answered with a message the agent can carry on from, not with an error (ON_BLOCK=message)")
	}
	for _, problem := range mistypedLabels(envPolicy) {
		log.Printf("warning: %s", problem)
	}
	startConsole(consoleAddr(), console.Handler(recorder, console.Info{
		Version:        b.version(),
		Listen:         cfg.ListenAddr,
		Upstream:       cfg.Upstream.String(),
		RecordDir:      recordCfg.Dir,
		ArgumentValues: recordCfg.argumentValues,
		RetentionDays:  recordCfg.RetentionDays,
		UserBudget:     users.Limit(),
		Labels:         func(tool string) []string { return knownLabels(policy.Get(), tool) },
		LocalOnly:      console.IsLocalAddr(consoleAddr()),
	}))
	if err := http.ListenAndServe(cfg.ListenAddr, mux); err != nil {
		log.Fatal(err)
	}
}
