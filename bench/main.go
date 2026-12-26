// Command bench measures the delay Stoplog adds to an agent's traffic.
//
// It runs a scripted model, starts the Stoplog binary in front of it, and
// sends the same requests to the model directly and through Stoplog, from
// many agents at once. The model writes into every answer when it had the
// request and when it sent each part, so what is compared is the way
// there and back alone, without the model's own (scripted) waiting. The
// difference between the two ways is what Stoplog adds.
//
//	go build -o bin/stoplog ./cmd/stoplog && go run ./bench
//
// See docs/benchmarks.md for the method and for results.
package main

import (
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
)

func main() {
	var (
		bin      = flag.String("bin", "bin/stoplog", "the Stoplog binary to measure")
		streams  = flag.String("streams", "1,100,1000", "how many agents send at once, one run per number")
		sizes    = flag.String("sizes", "4,20,200,1000", "request sizes in kB for the run by size (\"\" for no such run)")
		size     = flag.Int("size", 20, "request size in kB for the runs by number of agents")
		requests = flag.Int("requests", 5, "timed requests per agent and run")
		rounds   = flag.Int("rounds", 3, "how often each run is repeated, directly and through Stoplog in turn")
		chunks   = flag.Int("chunks", 50, "chunks in a streamed answer")
		gap      = flag.Duration("gap", 20*time.Millisecond, "time between two chunks")
		think    = flag.Duration("think", 200*time.Millisecond, "time before the model's first byte")
		cpus     = flag.Int("cpus", 0, "GOMAXPROCS for Stoplog (0: all of the machine's)")
		settings = flag.String("env", "", "more settings for Stoplog, as NAME=value separated by commas")
		verbose  = flag.Bool("v", false, "print each round's own numbers to standard error")
		keepLog  = flag.String("log", "", "keep Stoplog's log in this file")
	)
	flag.Parse()

	m := newModel(*think, *gap, *chunks)
	modelURL := serve(m)

	env := []string{"CONSOLE_ADDR=off"}
	if *cpus > 0 {
		env = append(env, "GOMAXPROCS="+strconv.Itoa(*cpus))
	}
	if *settings != "" {
		env = append(env, strings.Split(*settings, ",")...)
	}
	s, err := startStoplog(*bin, modelURL, env, *keepLog)
	if err != nil {
		log.Fatal(err)
	}
	defer s.stop()

	l := newLoad()
	cycle := *think + time.Duration(*chunks)**gap
	fmt.Printf("%s, %s\n", s.version, time.Now().Format("2 January 2006"))
	fmt.Printf("%s, %d threads, %s/%s, %s\n", cpuName(), runtime.NumCPU(), runtime.GOOS, runtime.GOARCH, runtime.Version())
	fmt.Printf("Stoplog's settings: %s\n", strings.Join(env, " "))
	fmt.Printf("A streamed answer: %d chunks, %s apart, the first after %s. %d timed requests per agent, %d rounds.\n\n",
		*chunks, *gap, *think, *requests, *rounds)

	// By number of agents.
	fmt.Printf("## By number of agents at once (requests of %d kB)\n\n", *size)
	fmt.Println("| Agents | Measured | Direct, median | Direct, slowest 1% | Through Stoplog, median | Through Stoplog, slowest 1% | Added, median | Added, slowest 1% |")
	fmt.Println("| --- | --- | --- | --- | --- | --- | --- | --- |")
	var uses []use
	for _, n := range ints(*streams) {
		for _, kind := range []string{kindText, kindTool, kindPlain} {
			direct, through := &times{}, &times{}
			u := use{agents: n, kind: kind}
			for r := 0; r < *rounds; r++ {
				direct.add(l.measure(modelURL, kind, n, *requests, *size<<10, cycle, nil))
				before, conns := s.cpu(), opened.Load()
				t := l.measure(s.url, kind, n, *requests, *size<<10, cycle, func() { u.first.add(s.logged()) })
				u.cpu += s.cpu() - before
				u.conns += opened.Load() - conns
				through.add(t)
				if *verbose {
					fmt.Fprintf(os.Stderr, "%d agents, %s, round %d through Stoplog: first %s / %s, chunk %s / %s, end %s / %s, %d errors\n", n, kind, r+1,
						ms(quantile(t.First, 0.5)), ms(quantile(t.First, 0.99)), ms(quantile(t.Chunk, 0.5)), ms(quantile(t.Chunk, 0.99)),
						ms(quantile(t.End, 0.5)), ms(quantile(t.End, 0.99)), t.Errors)
				}
			}
			u.seconds, u.requests, u.errors = through.Seconds, through.Requests, through.Errors+direct.Errors
			u.later.add(s.logged())
			u.memory = s.peakMemory()
			uses = append(uses, u)
			switch kind {
			case kindText:
				row(n, "Streamed answer: until the first word", direct.First, through.First)
				row(n, "Streamed answer: each chunk", direct.Chunk, through.Chunk)
			case kindTool:
				row(n, "Streamed tool call: until it is complete", sum(direct.Up, direct.End), sum(through.Up, through.End))
			case kindPlain:
				row(n, "Plain answer: the whole answer", direct.First, through.First)
			}
		}
	}

	fmt.Print("\n## What Stoplog used\n\n")
	fmt.Println("| Agents | Kind of answer | Requests a second | CPU cores in use | Most memory | Connections opened to the model | Checks skipped: first requests | Checks skipped: later requests | Findings | Errors |")
	fmt.Println("| --- | --- | --- | --- | --- | --- | --- | --- | --- | --- |")
	for _, u := range uses {
		firsts := u.agents * *rounds
		fmt.Printf("| %d | %s | %.0f | %.2f | %d MB | %d for %d requests | %d of %d | %d of %d | %d | %d |\n", u.agents, u.kind, float64(u.requests)/u.seconds, u.cpu/u.seconds, u.memory>>20,
			u.conns, u.requests+firsts, u.first.skipped, firsts, u.later.skipped, u.requests,
			u.first.findings+u.later.findings, u.errors+u.first.other+u.later.other)
	}

	// By size of the request.
	if *sizes == "" {
		return
	}
	const agents = 100
	fmt.Printf("\n## By size of the request (%d agents at once, streamed answers)\n\n", agents)
	fmt.Println("| Request | Measured | Direct, median | Direct, slowest 1% | Through Stoplog, median | Through Stoplog, slowest 1% | Added, median | Added, slowest 1% | Checks skipped: first requests | Checks skipped: later requests |")
	fmt.Println("| --- | --- | --- | --- | --- | --- | --- | --- | --- | --- |")
	for _, kb := range ints(*sizes) {
		direct, through := &times{}, &times{}
		var first, later logCount
		for r := 0; r < *rounds; r++ {
			direct.add(l.measure(modelURL, kindText, agents, *requests, kb<<10, cycle, nil))
			through.add(l.measure(s.url, kindText, agents, *requests, kb<<10, cycle, func() { first.add(s.logged()) }))
			later.add(s.logged())
		}
		fmt.Printf("| %d kB | Until the first word %s | %d of %d | %d of %d |\n", kb, cells(direct.First, through.First),
			first.skipped, agents**rounds, later.skipped, through.Requests)
	}
}

// use is what one run through Stoplog cost it.
type use struct {
	agents   int
	kind     string
	requests int
	errors   int
	seconds  float64
	cpu      float64 // seconds of processor time
	memory   int64   // the most memory in use so far, in bytes
	conns    int64   // connections it opened to the model
	// What Stoplog logged while the agents sent their first request, in
	// which it meets a whole conversation at once, and after that.
	first, later logCount
}

func row(agents int, what string, direct, through []int64) {
	fmt.Printf("| %d | %s %s |\n", agents, what, cells(direct, through))
}

func cells(direct, through []int64) string {
	dm, dp := quantile(direct, 0.5), quantile(direct, 0.99)
	tm, tp := quantile(through, 0.5), quantile(through, 0.99)
	return fmt.Sprintf("| %s | %s | %s | %s | %s | %s", ms(dm), ms(dp), ms(tm), ms(tp), ms(tm-dm), ms(tp-dp))
}

func ms(d time.Duration) string {
	return strconv.FormatFloat(float64(d)/1e6, 'f', 2, 64) + " ms"
}

func sum(a, b []int64) []int64 {
	out := make([]int64, min(len(a), len(b)))
	for i := range out {
		out[i] = a[i] + b[i]
	}
	return out
}

func ints(list string) []int {
	var out []int
	for _, f := range strings.Split(list, ",") {
		n, err := strconv.Atoi(strings.TrimSpace(f))
		if err != nil || n <= 0 {
			log.Fatalf("%q is not a list of numbers", list)
		}
		out = append(out, n)
	}
	return out
}

// opened counts the connections the model has accepted. During a run
// through Stoplog they are the ones Stoplog opened.
var opened atomic.Int64

// serve starts h on a free port of this machine and returns its address.
func serve(h http.Handler) string {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		log.Fatal(err)
	}
	srv := &http.Server{Handler: h, ConnState: func(_ net.Conn, state http.ConnState) {
		if state == http.StateNew {
			opened.Add(1)
		}
	}}
	go srv.Serve(ln)
	return "http://" + ln.Addr().String()
}

// stoplog is the running program under measurement.
type stoplog struct {
	cmd     *exec.Cmd
	url     string
	version string
	logPath string
	keepLog bool
	logRead int64
}

// startStoplog runs the binary in front of the model, with the given
// settings and nothing from this process's environment, so that a setting
// exported in the shell does not change what is measured.
func startStoplog(bin, modelURL string, env []string, logPath string) (*stoplog, error) {
	out, err := exec.Command(bin, "version").Output()
	if err != nil {
		return nil, fmt.Errorf("%s: %v (build it first: go build -o bin/stoplog ./cmd/stoplog)", bin, err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	addr := ln.Addr().String()
	ln.Close()

	var logFile *os.File
	if logPath != "" {
		logFile, err = os.Create(logPath)
	} else {
		logFile, err = os.CreateTemp("", "stoplog-bench-*.log")
	}
	if err != nil {
		return nil, err
	}
	s := &stoplog{url: "http://" + addr, version: strings.TrimSpace(string(out)), logPath: logFile.Name(), keepLog: logPath != ""}
	s.cmd = exec.Command(bin)
	s.cmd.Env = append([]string{"SIDECAR_ADDR=" + addr, "UPSTREAM_URL=" + modelURL}, env...)
	s.cmd.Stdout, s.cmd.Stderr = logFile, logFile
	if err := s.cmd.Start(); err != nil {
		return nil, err
	}
	for i := 0; ; i++ {
		resp, err := http.Get(s.url + "/healthz")
		if err == nil {
			resp.Body.Close()
			break
		}
		if i == 100 {
			s.stop()
			return nil, fmt.Errorf("Stoplog did not start; its log is %s", s.logPath)
		}
		time.Sleep(50 * time.Millisecond)
	}
	s.logged() // the start-up lines are not findings
	return s, nil
}

func (s *stoplog) stop() {
	s.cmd.Process.Kill()
	s.cmd.Wait()
	if !s.keepLog {
		os.Remove(s.logPath)
	}
}

// logCount is what Stoplog wrote to its log over some time.
type logCount struct {
	skipped  int // checks that did not finish in their time
	findings int
	other    int // anything else
}

func (c *logCount) add(skipped, findings, other int) {
	c.skipped += skipped
	c.findings += findings
	c.other += other
}

// logged counts what Stoplog has written to its log since the last call:
// checks it skipped because they did not finish in their time, findings,
// and anything else (an error forwarding a request, for example).
func (s *stoplog) logged() (skipped, findings, other int) {
	// A line is written when the request is let through, which is before
	// the answer is back; give the last ones a moment to be in the file.
	time.Sleep(50 * time.Millisecond)
	b, err := os.ReadFile(s.logPath)
	if err != nil || int64(len(b)) < s.logRead {
		return
	}
	lines := strings.Split(string(b[s.logRead:]), "\n")
	s.logRead = int64(len(b))
	for _, line := range lines {
		switch {
		case strings.TrimSpace(line) == "":
		case strings.Contains(line, "skipped (budget exceeded)"):
			skipped++
		case strings.Contains(line, "finding"):
			findings++
		default:
			other++
		}
	}
	return
}

// cpu is the processor time Stoplog has used so far, in seconds. Read from
// /proc, so it is 0 where there is none.
func (s *stoplog) cpu() float64 {
	b, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(s.cmd.Process.Pid), "stat"))
	if err != nil {
		return 0
	}
	// The fields after the command's name, which may contain spaces.
	f := strings.Fields(string(b[strings.LastIndexByte(string(b), ')')+1:]))
	if len(f) < 13 {
		return 0
	}
	user, _ := strconv.ParseFloat(f[11], 64)
	system, _ := strconv.ParseFloat(f[12], 64)
	return (user + system) / 100 // clock ticks, 100 a second on Linux
}

// peakMemory is the most memory Stoplog has had in use, in bytes.
func (s *stoplog) peakMemory() int64 {
	b, _ := os.ReadFile(filepath.Join("/proc", strconv.Itoa(s.cmd.Process.Pid), "status"))
	for _, line := range strings.Split(string(b), "\n") {
		if rest, ok := strings.CutPrefix(line, "VmHWM:"); ok {
			kb, _ := strconv.ParseInt(strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(rest), "kB")), 10, 64)
			return kb << 10
		}
	}
	return 0
}

func cpuName() string {
	b, _ := os.ReadFile("/proc/cpuinfo")
	for _, line := range strings.Split(string(b), "\n") {
		if strings.HasPrefix(line, "model name") {
			if _, name, ok := strings.Cut(line, ":"); ok {
				return strings.TrimSpace(name)
			}
		}
	}
	return "processor unknown"
}
