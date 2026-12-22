package main

import (
	"log"
	"net"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/o7k7/stoplog/detect"
)

// defaultConsoleAddr is reachable from this machine only: the console has
// no login, and it shows what every agent did.
const defaultConsoleAddr = "127.0.0.1:8889"

// consoleAddr is where the console listens: CONSOLE_ADDR, or the default.
// "off" (or "none", "false", "0") means no console.
func consoleAddr() string {
	switch v := strings.TrimSpace(os.Getenv("CONSOLE_ADDR")); strings.ToLower(v) {
	case "":
		return defaultConsoleAddr
	case "off", "none", "false", "0":
		return ""
	default:
		return v
	}
}

// startConsole serves the console on addr from a goroutine of its own. The
// console is a convenience: if its address can't be used, the proxy still
// starts, and the log says why there is no console.
func startConsole(addr string, h http.Handler) {
	if addr == "" {
		log.Print("console is off (CONSOLE_ADDR)")
		return
	}
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		log.Printf("console not started: %v; the proxy runs without it (set CONSOLE_ADDR to another address, or to off)", err)
		return
	}
	srv := &http.Server{Handler: h, ReadHeaderTimeout: 5 * time.Second}
	go func() {
		if err := srv.Serve(ln); err != nil {
			log.Printf("console stopped: %v", err)
		}
	}()
	log.Print(describeConsole(ln.Addr().String(), addr))
}

// describeConsole is the log line for a started console. listening is the
// address in use, asked the one that was configured.
func describeConsole(listening, asked string) string {
	host, port, _ := net.SplitHostPort(listening)
	if ip := net.ParseIP(host); ip != nil && ip.IsLoopback() {
		return "console: open http://" + listening + " in a browser on this machine to see what your agents did"
	}
	if ip := net.ParseIP(host); host == "" || (ip != nil && ip.IsUnspecified()) {
		listening = "localhost:" + port
	}
	return "console: http://" + listening + " (CONSOLE_ADDR=" + asked + "); it has no login, so anyone who can reach that address can read the record"
}

// knownLabels lists what the policy says a tool does, in the order the
// labels are documented in. Names no check knows are left out.
func knownLabels(p detect.Policy, tool string) []string {
	var out []string
	for _, label := range detect.ToolLabelNames {
		if p.HasLabel(tool, label) {
			out = append(out, label)
		}
	}
	return out
}
