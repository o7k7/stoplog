package main

import (
	"context"
	"fmt"
	"log"
	"net/http"
	"os"
	"runtime/debug"

	"github.com/o7k7/stoplog/console"
	"github.com/o7k7/stoplog/detect"
	"github.com/o7k7/stoplog/proxy"
	"github.com/o7k7/stoplog/record"
	"github.com/o7k7/stoplog/telemetry"
	"github.com/o7k7/stoplog/transport"
)

// version is set by release builds with -ldflags "-X main.version=v0.1.0".
// A build made with "go install …@v0.1.0" has no ldflags, so buildVersion
// falls back to the module version the Go toolchain records.
var version = ""

const usage = `Stoplog is a proxy that sits between an AI agent and its model provider,
checks every tool call against a policy, and forwards the traffic.

Usage:
  stoplog            start the proxy
  stoplog test       try fake bad calls against your settings and show what is blocked
  stoplog verify     check that the record in RECORD_DIR has not been changed
  stoplog version    print the version
  stoplog help       print this text

Stoplog is configured with environment variables. The most common ones:
  SIDECAR_ADDR       address to listen on (default 127.0.0.1:8888)
  UPSTREAM_URL       provider to forward to (default https://api.openai.com)
  TOOL_ALLOWLIST     comma-separated tools the agent may call
  FAIL_CLOSED_TYPES  finding types that block the request instead of only reporting
  ON_BLOCK           what the agent gets on a block: "error" (default) or "message"
  TOKEN_BUDGET       tokens a session may use
  EVENTS_FILE        file to append findings to, one JSON object per line
  RECORD_DIR         directory to keep the record of every agent action in
  CONSOLE_ADDR       address of the page that shows the record (default 127.0.0.1:8889, "off" for none)

Point your agent's OPENAI_BASE_URL or ANTHROPIC_BASE_URL at the listen address.
Full list of settings: https://github.com/o7k7/stoplog#configuration
`

func buildVersion() string {
	if version != "" {
		return version
	}
	if info, ok := debug.ReadBuildInfo(); ok && info.Main.Version != "" && info.Main.Version != "(devel)" {
		return info.Main.Version
	}
	return "dev"
}

func main() {
	if len(os.Args) > 1 {
		switch os.Args[1] {
		case "version", "--version", "-v":
			fmt.Println("stoplog", buildVersion())
			return
		case "test":
			os.Exit(testCommand(os.Stdout))
		case "verify":
			os.Exit(verifyCommand(os.Stdout, os.Args[2:]))
		case "help", "--help", "-h":
			fmt.Print(usage)
			return
		default:
			fmt.Fprintf(os.Stderr, "stoplog: unknown argument %q\n\n%s", os.Args[1], usage)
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
	// tier2 (injection/escalation/exfiltration/chain detection) is nil here
	// — this is the open-source build, which runs tier1 checks only. A
	// proprietary build wires in the real detectpro.Plugin instead.
	detector := detect.NewProxyDetector(policy, provider, cost, emitter, nil)
	detector.WatchToolDefinitions(watchToolDefinitions())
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

	// A control-plane-edited policy (web console) overrides the env-loaded
	// one once fetched; a failed/absent fetch leaves env defaults in place.
	detect.PollPolicy(context.Background(), policy, telemetryCfg.Endpoint, telemetryCfg.APIKey)

	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		w.Write([]byte("ok"))
	})
	mux.Handle("/", proxy.New(cfg, detector, sink, detector))

	log.Printf("Stoplog %s listening on %s, forwarding to %s", buildVersion(), cfg.ListenAddr, cfg.Upstream)
	log.Print(recordCfg.describe())
	if !watchToolDefinitions() {
		log.Print("changed tool definitions are not looked for (WATCH_TOOL_DEFINITIONS=false)")
	}
	if cfg.UserIDKey != "" {
		log.Print("end users are recorded as keyed hashes of the ids the agents send (USER_ID_KEY)")
	}
	if cfg.OnBlock == proxy.BlockWithMessage {
		log.Print("a block is answered with a message the agent can carry on from, not with an error (ON_BLOCK=message)")
	}
	for _, problem := range mistypedLabels(envPolicy) {
		log.Printf("warning: %s", problem)
	}
	startConsole(consoleAddr(), console.Handler(recorder, console.Info{
		Version:        buildVersion(),
		Listen:         cfg.ListenAddr,
		Upstream:       cfg.Upstream.String(),
		RecordDir:      recordCfg.Dir,
		ArgumentValues: recordCfg.argumentValues,
		RetentionDays:  recordCfg.RetentionDays,
		Labels:         func(tool string) []string { return knownLabels(policy.Get(), tool) },
		LocalOnly:      console.IsLocalAddr(consoleAddr()),
	}))
	if err := http.ListenAndServe(cfg.ListenAddr, mux); err != nil {
		log.Fatal(err)
	}
}
