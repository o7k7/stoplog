# What Stoplog adds to a request

Every request an agent sends, and every answer it gets, passes through Stoplog. This page says how much time that takes, how it was measured, and what the numbers do not cover.

## In short

Measured on 25 December 2026 on one desktop machine, with Stoplog's default settings, a request of 20 kB, and 100 or 1,000 agents sending at once:

| | Median | Slowest 1% |
| --- | --- | --- |
| Added until the first word of a streamed answer | 0.5 ms | 1.2 ms |
| Added to each later chunk of the stream | 0.05 to 0.11 ms | 0.14 to 0.49 ms |
| Added until a streamed tool call is complete | 0.6 to 0.8 ms | 1.0 to 1.7 ms |
| Added to a plain answer | 0.5 ms | 0.9 to 2.0 ms |

Stoplog used about 0.2 processor cores for 100 agents and 1.5 cores for 1,000.

Two limits came out of the measurement:

- **The time grows with the size of the request,** because Stoplog reads the whole conversation every time: 0.2 ms added for 4 kB, 3 ms for 200 kB, 14 ms for 1 MB.
- **A request near 1 MB is not always checked.** The check has 8 ms. At 1 MB it ran out of time for 421 of 1,800 requests, and those were forwarded unchecked. A slower processor reaches that point with a smaller request. Add `detection_skipped` to `FAIL_CLOSED_TYPES` to refuse such a request instead.

## How it was measured

One program, [bench](../bench), runs three things on the same machine:

- **A scripted model.** It answers Chat Completions requests from a script: a plain answer, or a stream of 50 chunks, 20 ms apart, that starts 200 ms after the request. It writes into every answer when it had the whole request and when it sent each part.
- **Stoplog,** built from this repository and started in front of the model with nothing set but its address and the model's. It reports and does not block, which is the default. The console is off; the record is kept in memory.
- **The agents.** Each sends a request, reads the answer to its end, and sends the next: one request that is not timed, then five that are. Each agent is a session of its own.

Every run is made twice in turn, three times over: once straight to the model, once through Stoplog. Because the model says when it sent what, the time compared is the way there and back alone, without the model's own waiting. "Added" is the difference between the two ways, at the median and at the slowest 1%.

The request is what an agent sends in the middle of a task: a system prompt, eight tool definitions, and a history of tool calls and their results, 20 kB long unless the table says otherwise. Nothing in it is a finding, so Stoplog reports nothing during the runs.

What "until a streamed tool call is complete" means: text passes through chunk by chunk, but once a tool call starts, Stoplog holds its chunks until the stream ends and checks the call whole. The first piece of a tool call therefore reaches the agent later than it would directly, by as long as the model takes to finish the call. The complete call, which is what an agent can act on, arrives 0.6 to 0.8 ms later.

## Results

AMD Ryzen 7 7800X3D (16 threads), Linux, Go 1.26.3. Stoplog built from the commit that added this page, after v0.11.0.

### By number of agents at once

| Agents | Measured | Direct, median | Direct, slowest 1% | Through Stoplog, median | Through Stoplog, slowest 1% | Added, median | Added, slowest 1% |
| --- | --- | --- | --- | --- | --- | --- | --- |
| 1 | Streamed answer: until the first word | 0.23 ms | 0.34 ms | 1.10 ms | 3.72 ms | 0.87 ms | 3.38 ms |
| 1 | Streamed answer: each chunk | 0.04 ms | 0.39 ms | 0.09 ms | 2.84 ms | 0.06 ms | 2.45 ms |
| 1 | Streamed tool call: until it is complete | 0.17 ms | 0.28 ms | 0.88 ms | 1.15 ms | 0.71 ms | 0.87 ms |
| 1 | Plain answer: the whole answer | 0.20 ms | 0.26 ms | 0.92 ms | 1.31 ms | 0.72 ms | 1.05 ms |
| 100 | Streamed answer: until the first word | 0.11 ms | 0.24 ms | 0.63 ms | 1.41 ms | 0.53 ms | 1.17 ms |
| 100 | Streamed answer: each chunk | 0.02 ms | 0.06 ms | 0.07 ms | 0.20 ms | 0.05 ms | 0.14 ms |
| 100 | Streamed tool call: until it is complete | 0.08 ms | 0.18 ms | 0.64 ms | 1.12 ms | 0.56 ms | 0.95 ms |
| 100 | Plain answer: the whole answer | 0.10 ms | 0.20 ms | 0.59 ms | 1.08 ms | 0.49 ms | 0.88 ms |
| 1,000 | Streamed answer: until the first word | 0.10 ms | 0.26 ms | 0.63 ms | 1.43 ms | 0.53 ms | 1.18 ms |
| 1,000 | Streamed answer: each chunk | 0.03 ms | 0.15 ms | 0.13 ms | 0.63 ms | 0.11 ms | 0.49 ms |
| 1,000 | Streamed tool call: until it is complete | 0.10 ms | 0.23 ms | 0.86 ms | 1.96 ms | 0.76 ms | 1.73 ms |
| 1,000 | Plain answer: the whole answer | 0.09 ms | 0.17 ms | 0.63 ms | 2.16 ms | 0.53 ms | 1.99 ms |

The rows for one agent rest on 15 requests each, so their slowest 1% is a single request or a handful of chunks. Their medians are higher than with 100 agents in the direct column as well, so that difference is the machine's and not Stoplog's.

### What Stoplog used

| Agents | Kind of answer | Requests a second | Processor cores in use | Most memory | Checks skipped |
| --- | --- | --- | --- | --- | --- |
| 100 | streamed | 57 | 0.18 | 54 MB | 0 |
| 100 | streamed, with a tool call | 57 | 0.21 | 63 MB | 0 |
| 100 | plain | 179 | 0.17 | 62 MB | 0 |
| 1,000 | streamed | 563 | 1.23 | 335 MB | 0 |
| 1,000 | streamed, with a tool call | 559 | 1.54 | 385 MB | 0 |
| 1,000 | plain | 1,739 | 1.54 | 387 MB | 0 |

Memory is the most the process held at any moment up to that run. With 1,000 agents streaming, Stoplog passes on about 28,000 chunks a second.

### By size of the request

100 agents at once, streamed answers, time until the first word.

| Request | Direct, median | Through Stoplog, median | Through Stoplog, slowest 1% | Added, median | Added, slowest 1% | Checks skipped |
| --- | --- | --- | --- | --- | --- | --- |
| 4 kB | 0.07 ms | 0.27 ms | 0.46 ms | 0.20 ms | 0.35 ms | 0 of 1,800 |
| 20 kB | 0.09 ms | 0.52 ms | 0.80 ms | 0.44 ms | 0.64 ms | 0 of 1,800 |
| 200 kB | 0.22 ms | 3.18 ms | 5.77 ms | 2.97 ms | 5.31 ms | 0 of 1,800 |
| 1,000 kB | 0.57 ms | 14.31 ms | 18.57 ms | 13.73 ms | 16.90 ms | 421 of 1,800 |

The added time is more than the check alone: Stoplog also has to receive the whole request before it can look at it, and then send it on. The check by itself, measured without any network (`go test ./detect -run '^$' -bench Detect`), takes 0.17 ms for 20 kB, 1.7 ms for 200 kB and 8.0 ms for 1 MB.

### With two processor threads

The same runs with Stoplog held to two threads (`GOMAXPROCS=2`), which is closer to what a sidecar container gets.

| Agents | Measured | Added, median | Added, slowest 1% | Checks skipped |
| --- | --- | --- | --- | --- |
| 100 | Streamed answer: until the first word | 0.41 ms | 0.72 ms | 0 of 1,800 |
| 100 | Streamed answer: each chunk | 0.04 ms | 0.14 ms | |
| 100 | Streamed tool call: until it is complete | 0.62 ms | 6.68 ms | 0 of 1,800 |
| 100 | Plain answer: the whole answer | 0.55 ms | 1.20 ms | 0 of 1,800 |
| 1,000 | Streamed answer: until the first word | 0.91 ms | 9.18 ms | 0 of 18,000 |
| 1,000 | Streamed answer: each chunk | 0.61 ms | 6.48 ms | |
| 1,000 | Streamed tool call: until it is complete | 3.19 ms | 387 ms | 60 of 18,000 |
| 1,000 | Plain answer: the whole answer | 4.81 ms | 88 ms | 426 of 18,000 |

Two threads are enough for 100 agents and not for 1,000: the slowest requests wait for a free thread, and some checks run out of their 8 ms. How many threads 1,000 agents need was not measured. Without a limit Stoplog used 1.5 cores on average for them, and more at moments.

### With the record kept in files

With `RECORD_DIR` set, the numbers were the same as without it, within what one run differs from the next: 0.5 ms added until the first word at 100 and at 1,000 agents, and 1.0 and 1.6 ms for the slowest 1%.

## What these numbers do not say

- **They are from one fast desktop processor.** A cloud machine's cores are slower, often by half. Expect the times to grow accordingly, and the size at which checks are skipped to shrink.
- **There is no network in them.** Model, Stoplog and agents ran on one machine. Next to your agent, Stoplog adds a local hop; the way to the provider is as long as before.
- **The connection to the model was not encrypted.** To a real provider Stoplog opens TLS connections and keeps them open, so the handshake is paid once per connection and not per request.
- **They are for the open-source build.** The paid build's additional checks were not measured.
- **Blocking was off,** and nothing in the traffic was a finding.
- **Memory over days was not measured.** The runs lasted minutes.
- **The machine was not idle.** Other programs were running. The "direct" columns show how much the measurement itself varies. Runs that were disturbed were repeated, and in the run with the record in files one row of eight was disturbed again.
- **This is not a test of how much Stoplog can carry.** The agents waited for each answer before sending the next request.

## What the measurement changed

Under load, Stoplog opened a new connection to the model for half to two thirds of the requests: Go keeps two idle connections per host unless told otherwise. It now keeps up to 1,024, and in the runs above 1,000 agents needed about 900 connections for 54,000 requests. Against a provider reached over HTTP/2, which OpenAI's and Anthropic's own APIs are, one connection carried every request before as well.

## Run it yourself

```bash
make bench
```

That builds Stoplog and runs everything above except the two extra runs, in about ten minutes. For those:

```bash
go run ./bench -cpus 2 -streams 100,1000 -sizes ""
go run ./bench -env RECORD_DIR=/tmp/stoplog-record -streams 100,1000 -sizes ""
```

`go run ./bench -h` lists the rest: the number of agents, the size of the request, the shape of the streamed answer, and `-v` for each round's own numbers. Leave the machine alone while it runs.
