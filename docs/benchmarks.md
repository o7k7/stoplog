# What Stoplog adds to a request

Every request an agent sends, and every answer it gets, passes through Stoplog. This page says how much time that takes, how it was measured, and what the numbers do not cover.

## In short

Measured on 25 December 2026 on one desktop machine, with Stoplog's default settings, a conversation of 20 kB, and 100 or 1,000 agents sending at once:

| | Median | Slowest 1% |
| --- | --- | --- |
| Added until the first word of a streamed answer | 0.2 to 0.3 ms | 0.4 to 0.8 ms |
| Added to each later chunk of the stream | 0.04 to 0.14 ms | 0.11 to 0.52 ms |
| Added until a streamed tool call is complete | 0.3 to 0.7 ms | 0.8 to 1.5 ms |
| Added to a plain answer | 0.3 ms | 0.5 to 1.0 ms |

Stoplog used about 0.2 processor cores for 100 agents and 1.1 to 1.7 cores for 1,000.

Two things to know about long conversations:

- **The length of a conversation hardly matters.** An agent sends its whole conversation with every request, and Stoplog reads only what a request adds to it: 0.2 ms added for a conversation of 20 kB, 0.4 ms for 200 kB, 0.9 ms for 1 MB. What still grows is the time to receive the request and pass it on.
- **The first request of a conversation that is already long is the exception.** Stoplog reads such a conversation whole once: when it is started in the middle of one, after a change of the policy, or after a pause of two hours. A check has 8 ms. For a conversation of 1 MB that was not enough: all 300 such first requests were forwarded before the check had finished. The check finishes all the same, and the request after it is read like any other. Add `detection_skipped` to `FAIL_CLOSED_TYPES` to refuse such a request; sent again, it is checked in time.

## How it was measured

One program, [bench](../bench), runs three things on the same machine:

- **A scripted model.** It answers Chat Completions requests from a script: a plain answer, or a stream of 50 chunks, 20 ms apart, that starts 200 ms after the request. It writes into every answer when it had the whole request and when it sent each part.
- **Stoplog,** built from this repository and started in front of the model with nothing set but its address and the model's. It reports and does not block, which is the default. The console is off; the record is kept in memory.
- **The agents.** Each sends a request, reads the answer to its end, and sends the next: one request that is not timed, then five that are. Each agent is a session of its own, and each of its requests is the one before with one more tool call and its result, which is how an agent's conversation grows.

Every run is made twice in turn, three times over: once straight to the model, once through Stoplog. Because the model says when it sent what, the time compared is the way there and back alone, without the model's own waiting. "Added" is the difference between the two ways, at the median and at the slowest 1%.

The request is what an agent sends in the middle of a task: a system prompt, eight tool definitions, and a history of tool calls and their results, 20 kB long at the start unless the table says otherwise. Nothing in it is a finding, so Stoplog reports nothing during the runs.

The request that is not timed is an agent's first, in which Stoplog meets the conversation whole. The tables say apart how many checks ran out of their time on those first requests and on the timed ones.

What "until a streamed tool call is complete" means: text passes through chunk by chunk, but once a tool call starts, Stoplog holds its chunks until the stream ends and checks the call whole. The first piece of a tool call therefore reaches the agent later than it would directly, by as long as the model takes to finish the call. The complete call, which is what an agent can act on, arrives 0.3 to 0.7 ms later.

## Results

AMD Ryzen 7 7800X3D (16 threads), Linux, Go 1.26.3. Stoplog built from the commit that made it read only the new part of a conversation, after v0.12.0.

### By number of agents at once

| Agents | Measured | Direct, median | Direct, slowest 1% | Through Stoplog, median | Through Stoplog, slowest 1% | Added, median | Added, slowest 1% |
| --- | --- | --- | --- | --- | --- | --- | --- |
| 1 | Streamed answer: until the first word | 0.24 ms | 0.31 ms | 0.63 ms | 0.89 ms | 0.39 ms | 0.57 ms |
| 1 | Streamed answer: each chunk | 0.04 ms | 0.10 ms | 0.08 ms | 0.20 ms | 0.04 ms | 0.10 ms |
| 1 | Streamed tool call: until it is complete | 0.15 ms | 0.28 ms | 0.55 ms | 0.90 ms | 0.39 ms | 0.61 ms |
| 1 | Plain answer: the whole answer | 0.14 ms | 0.18 ms | 0.52 ms | 0.74 ms | 0.38 ms | 0.56 ms |
| 100 | Streamed answer: until the first word | 0.10 ms | 0.23 ms | 0.31 ms | 0.64 ms | 0.21 ms | 0.42 ms |
| 100 | Streamed answer: each chunk | 0.02 ms | 0.04 ms | 0.06 ms | 0.15 ms | 0.04 ms | 0.11 ms |
| 100 | Streamed tool call: until it is complete | 0.10 ms | 0.28 ms | 0.42 ms | 1.03 ms | 0.31 ms | 0.75 ms |
| 100 | Plain answer: the whole answer | 0.13 ms | 0.31 ms | 0.40 ms | 0.79 ms | 0.27 ms | 0.48 ms |
| 1,000 | Streamed answer: until the first word | 0.11 ms | 0.24 ms | 0.37 ms | 1.01 ms | 0.26 ms | 0.77 ms |
| 1,000 | Streamed answer: each chunk | 0.03 ms | 0.14 ms | 0.15 ms | 0.66 ms | 0.13 ms | 0.52 ms |
| 1,000 | Streamed tool call: until it is complete | 0.12 ms | 0.27 ms | 0.63 ms | 1.71 ms | 0.51 ms | 1.45 ms |
| 1,000 | Plain answer: the whole answer | 0.10 ms | 0.22 ms | 0.39 ms | 1.25 ms | 0.28 ms | 1.03 ms |

The rows for one agent rest on 15 requests each, so their slowest 1% is a single request or a handful of chunks. Their medians are higher than with 100 agents in the direct column as well, so that difference is the machine's and not Stoplog's.

### What Stoplog used

| Agents | Kind of answer | Requests a second | Processor cores in use | Most memory | Checks skipped |
| --- | --- | --- | --- | --- | --- |
| 100 | streamed | 65 | 0.18 | 60 MB | 0 |
| 100 | streamed, with a tool call | 66 | 0.24 | 72 MB | 0 |
| 100 | plain | 195 | 0.14 | 73 MB | 0 |
| 1,000 | streamed | 654 | 1.32 | 365 MB | 0 |
| 1,000 | streamed, with a tool call | 652 | 1.69 | 474 MB | 0 |
| 1,000 | plain | 1,884 | 1.06 | 474 MB | 0 |

Memory is the most the process held at any moment up to that run. With 1,000 agents streaming, Stoplog passes on about 33,000 chunks a second.

### By size of the request

100 agents at once, streamed answers, time until the first word. The size is that of the conversation at an agent's first request; each later request adds one tool call and its result to it.

| Conversation | Direct, median | Through Stoplog, median | Through Stoplog, slowest 1% | Added, median | Added, slowest 1% | Checks skipped: first requests | Checks skipped: later requests |
| --- | --- | --- | --- | --- | --- | --- | --- |
| 4 kB | 0.10 ms | 0.31 ms | 0.50 ms | 0.21 ms | 0.35 ms | 0 of 300 | 0 of 1,500 |
| 20 kB | 0.12 ms | 0.33 ms | 0.53 ms | 0.22 ms | 0.35 ms | 0 of 300 | 0 of 1,500 |
| 200 kB | 0.22 ms | 0.58 ms | 2.78 ms | 0.36 ms | 2.17 ms | 0 of 300 | 0 of 1,500 |
| 1,000 kB | 0.59 ms | 1.49 ms | 3.65 ms | 0.90 ms | 2.10 ms | 300 of 300 | 0 of 1,500 |

The times are those of the later requests. Up to v0.12.0 Stoplog read the whole conversation with every request, and the same table read 3.0 ms added at 200 kB and 13.7 ms at 1,000 kB, with about one check in four skipped at that size.

The check by itself, measured without any network (`go test ./detect -run '^$' -bench Detect`):

| Conversation | A request that adds one turn | The first request of the conversation | A request read whole (`REREAD_HISTORY=true`) |
| --- | --- | --- | --- |
| 4 kB | 0.008 ms | 0.06 ms | 0.04 ms |
| 20 kB | 0.009 ms | 0.27 ms | 0.16 ms |
| 200 kB | 0.019 ms | 2.5 ms | 1.5 ms |
| 1,000 kB | 0.067 ms | 12.6 ms | 7.2 ms |

A first request takes longer than a whole read of a conversation Stoplog knows, because every tool call in it is counted and recorded for the first time. It reaches the 8 ms a check has at about 650 kB on this machine.

### With two processor threads

The same runs with Stoplog held to two threads (`GOMAXPROCS=2`), which is closer to what a sidecar container gets.

| Agents | Measured | Added, median | Added, slowest 1% | Checks skipped |
| --- | --- | --- | --- | --- |
| 100 | Streamed answer: until the first word | 0.20 ms | 0.46 ms | 0 of 1,800 |
| 100 | Streamed answer: each chunk | 0.05 ms | 0.20 ms | |
| 100 | Streamed tool call: until it is complete | 0.29 ms | 0.58 ms | 0 of 1,800 |
| 100 | Plain answer: the whole answer | 0.26 ms | 0.63 ms | 0 of 1,800 |
| 1,000 | Streamed answer: until the first word | 0.48 ms | 9.0 ms | 0 of 18,000 |
| 1,000 | Streamed answer: each chunk | 0.51 ms | 5.6 ms | |
| 1,000 | Streamed tool call: until it is complete | 1.79 ms | 17.4 ms | 3 of 18,000 |
| 1,000 | Plain answer: the whole answer | 0.41 ms | 2.9 ms | 0 of 18,000 |

Two threads carry 100 agents with ease and 1,000 with little to spare: the medians stay under 2 ms, the slowest requests wait up to 17 ms for a free thread, and 3 of 18,000 checks ran out of their 8 ms. Stoplog used 0.8 to 1.1 cores for the 1,000.

### With the record kept in files

With `RECORD_DIR` set, the numbers were the same as without it, within what one run differs from the next: 0.2 ms added until the first word at 100 agents and 0.4 ms at 1,000, with 0.3 ms for the slowest 1% at 100 agents. At 1,000 agents the machine was disturbed during that one row (the direct way's slowest 1% was 1.8 ms, where it is 0.2 ms otherwise), so its 18.5 ms says nothing; the two rows after it show 1.0 and 1.7 ms.

## What these numbers do not say

- **They are from one fast desktop processor.** A cloud machine's cores are slower, often by half. Expect the times to grow accordingly, and the size at which a first request's check is skipped to shrink.
- **The conversations grew at their end, as conversations do.** A client that rewrites its history (drops its oldest messages, replaces a stretch by a summary) has the changed part and everything after it read again on that request. A marker that a client moves from one message to the next, as prompt caching does, costs the reading of those messages. A session that carries more than four conversations at once keeps what it knows of the four used last.
- **There is no network in them.** Model, Stoplog and agents ran on one machine. Next to your agent, Stoplog adds a local hop; the way to the provider is as long as before.
- **The connection to the model was not encrypted.** To a real provider Stoplog opens TLS connections and keeps them open, so the handshake is paid once per connection and not per request.
- **They are for the open-source build.** The paid build's additional checks were not measured.
- **Blocking was off,** and nothing in the traffic was a finding.
- **Memory over days was not measured.** The runs lasted minutes.
- **The machine was not idle.** Other programs were running. The "direct" columns show how much the measurement itself varies. Each run was started when the machine was quiet, rows that were disturbed all the same were repeated, and in the run with the record in files one row stayed disturbed.
- **This is not a test of how much Stoplog can carry.** The agents waited for each answer before sending the next request.

## What the measurement changed

**Stoplog reads only what a request adds to its conversation.** The first run of these measurements, on v0.12.0, showed the time growing with the conversation until a request of 1 MB no longer fitted the 8 ms a check has. Stoplog now keeps, for each conversation, where each message ended, a hash of it, and what it found there. A message whose bytes are the ones read before is not read again; what was found about its tool calls still counts, so a call that blocks keeps blocking for as long as it is in the conversation. Tests run random conversations through both ways of reading, with retries, changed and dropped messages and changes of the policy in between, and compare every decision, report and record entry. `REREAD_HISTORY=true` reads everything every time, as before.

**The request's `stream` field is looked for only when it is needed.** Finding it meant decoding the whole request, 5 ms for 1 MB, on every request and outside the check's 8 ms.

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
