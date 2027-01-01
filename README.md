# Stoplog

A transparent reverse proxy that enforces security policy on LLM API traffic — drop it between your AI agent and OpenAI or Anthropic with a single env var change, no code modifications required.

```
agent  →  OPENAI_BASE_URL=http://localhost:8888  →  Stoplog  →  api.openai.com
```

Runs synchronous, rule-based detection in the request/response path with an 8 ms budget, then forwards to the real provider unmodified regardless of the result (unless you opt into fail-closed per finding type). Zero third-party Go dependencies. Single static binary.

---

## See it stop an agent

```bash
git clone https://github.com/o7k7/stoplog && cd stoplog
./demo/run.sh
```

Three scenes of an agent going wrong and one ordinary task, each run with and without Stoplog. It needs Docker and no API key: the model is a script and the tools only pretend.

![The demo running in a terminal: each of the four scenes first without Stoplog, then with it](demo/demo.gif)

How the four scenes end:

| Scene | Without Stoplog | With Stoplog |
|---|---|---|
| A loop that never ends | 25 calls | 4 calls |
| The same email, sent again and again | 25 emails | 5 emails |
| A web page with hidden instructions | secrets posted | nothing posted |
| An ordinary task | 3 calls, answered | 3 calls, answered |

The agent is the same in both columns. Only the address it talks to differs. Run in a terminal, the demo then keeps Stoplog running so that you can open its console at `http://127.0.0.1:8889` and see the four conversations as it recorded them. [What the demo shows and how it is built](demo/README.md).

---

## What it detects (Tier 1)

All checks run in-process — no network call, no data leaves your environment.

| Finding | What triggers it | Env var to configure |
|---|---|---|
| `unauthorized_tool` | Tool call not in allowlist | `TOOL_ALLOWLIST` |
| `shell_metacharacters` | In a tool that runs commands: any of `` ; & \| ` $ ( ) { } < > `` in an argument. In any other tool: an argument that tries to start a command (`; rm …`, `\| sh`, `$(curl …)`, `/dev/tcp/`) | `SHELL_TOOLS` |
| `path_traversal` | `../`, `/etc/passwd`, `/etc/shadow` in arguments | — |
| `suspicious_url` | URL in arguments whose host isn't on the domain allowlist | `ALLOWED_DOMAINS` |
| `recursive_loop` | Same tool+args hash appears ≥ N times in the last 20 calls. Seen after the agent got the call, so it ends a loop but [does not stop a repeat](#an-action-that-must-not-run-twice) | `LOOP_THRESHOLD` |
| `subagent_fanout_explosion` | Parent session spawns more than N child sessions | `MAX_FANOUT` |
| `call_limit_exceeded` | A session makes more calls than its limit to one tool, to the tools with a label, or to tools altogether | `CALL_LIMITS` |
| `repeated_action` | A session makes the same call, with the same arguments, a second time to a tool you named | `NO_REPEAT` |
| `token_budget_exceeded` | Session's cumulative token usage crosses the budget | `TOKEN_BUDGET` |
| `user_token_budget_exceeded` | One end user (`X-Stoplog-User`) has used the tokens a user may use in a day, across all their sessions | `USER_TOKEN_BUDGET` |
| `tool_definition_changed` | A request offers the model a tool under a known name with a description or parameters Stoplog has not seen for it | `WATCH_TOOL_DEFINITIONS` |
| `quarantined_tool` | Tool on the auto-quarantine list (control plane only) | — |
| `detection_skipped` | A check ran out of its 8 ms budget (a streamed tool call gets 8 ms more for every 32 KB), so that request or response went through unchecked (or was refused, if listed in `FAIL_CLOSED_TYPES`) | — |
| `oversized_tool_call` | A streamed tool call was too long to hold until it was complete (4 MB of arguments, or from about 500 KB when they come a few characters at a time), so its arguments could not be checked | — |
| custom | User-defined regex matched against any argument string | `CUSTOM_ARG_PATTERNS` |

A tool call produces at most one finding of each type, quoting a short snippet around what matched.

By default every finding is logged and forwarded — the request is never blocked unless you opt in:

```bash
FAIL_CLOSED_TYPES=unauthorized_tool,path_traversal,shell_metacharacters
```

`call_limit_exceeded` counts actions where `token_budget_exceeded` counts cost: a refund, a bulk email or a deploy is an expensive mistake that uses few tokens. With the type in `FAIL_CLOSED_TYPES`, the call that would go over the limit is stopped in the model's answer, before your agent can run it. Without it, the call is reported once your agent has made it.

#### An action that must not run twice

A tool fails without saying whether it did its work, and the model calls it again: the customer gets two refunds. The loop check does not prevent this, even with `LOOP_THRESHOLD=2`. It counts a call when the agent sends it back as history, so the call that reaches the threshold has already been handed to the agent, and only the next request is refused. Name the tools for which a repeat does harm:

```bash
NO_REPEAT=create_refund,@sends
FAIL_CLOSED_TYPES=repeated_action
```

A session can then make each call to these tools once. The same call with the same arguments is stopped in the model's answer, before your agent can run it; a refund for another order goes through. When one answer asks for the same call twice, neither is let through, and the reason says to ask once. An entry is a tool or a label from `TOOL_LABELS`. With `ON_BLOCK=message` the model is told to check whether the first call worked. Without the type in `FAIL_CLOSED_TYPES`, the repeat is reported once your agent has made it.

- **It can't tell whether the first call worked.** When it did not, the repeat that would have been right is stopped as well. Leave out tools that are safe to call again.
- **A changed argument makes it another call.** If the model rewords an email or makes up a new request key, the repeat goes through. A call limit (`CALL_LIMITS=create_refund:1`) also stops that, and every other refund in the session.
- **Set `X-Stoplog-Session` for jobs that start with the same message every time.** Without it, runs that start with the same words count as one session, until four hours pass without a request, and the second run's email looks like a repeat. An agent on the Responses API that sends `previous_response_id` instead of the conversation needs the header too: its later requests hold nothing that tells one conversation from another.
- **A call counts once your agent has sent it, or its result, back to the model.** Two requests of one session at the same moment can both get the same call. What Stoplog knows is kept in memory, and a restart reads it again from the conversation, if your agent sends it.
- **A repeat that got through is only reported.** That happens when a check ran out of its 8 ms, for example. The conversation goes on, since refusing it would not undo the call.

The safest place to prevent a repeat is the tool itself: a request key that makes a second call return the first result.

#### A budget per user

`TOKEN_BUDGET` stops one conversation that costs too much. It does not stop one person who opens conversation after conversation, or whose agent is stuck retrying: the free-tier user who uses up what everyone shares.

```bash
USER_TOKEN_BUDGET=50000
FAIL_CLOSED_TYPES=user_token_budget_exceeded
```

Every answer's tokens are counted for the user your agent names in `X-Stoplog-User`, across all of that user's sessions, for one calendar day. The answer that takes a user to the budget is reported once as `user_token_budget_exceeded`. With the type in `FAIL_CLOSED_TYPES`, that user's next requests are refused until midnight, before they reach the provider; with `ON_BLOCK=message` the user gets a text saying so instead of an error.

- **One budget for every user.** There are no exceptions per user or per plan yet.
- **A request without the header belongs to no user** and is not counted. Stoplog can't check the name either: the budget holds against your users, not against an agent that makes names up.
- **It is checked before a request, and counted after an answer,** so the request that goes over is the last one let through, not the first one refused.
- **The day is the calendar day where Stoplog runs** (UTC in the container image).
- **Counts are kept in memory.** With `RECORD_DIR` set, the day's use is read back from the record at the start, so a restart does not hand everyone a fresh budget. Without it, it does.
- The console's Tokens page shows what each user has used of today's budget.

#### When a tool's definition changes

Every request tells the model which tools it has: their names, a description of each and their parameters. You looked at those once. When a tool server is updated, or an unpinned package pulls a new version, the description the model reads can change without anyone looking again, and a description is an instruction to the model. Stoplog remembers every definition it has seen and reports a new one under a known name:

```
[medium/tool_definition_changed] tool=send_email detail="its description changed since Stoplog first saw this tool 3 days ago, new definition 9c1b4e07"
```

- **It reports once per change,** says whether the description, the parameters or both changed, and never quotes the description.
- **With the type in `FAIL_CLOSED_TYPES`,** a request that carries a changed definition is refused, so the model never reads it. The definition Stoplog saw first stays the one that counts until Stoplog is restarted.
- **A tool that is new altogether is not reported.** `TOOL_ALLOWLIST` decides whether it may be called.
- **What it knows is kept in memory.** A change made while Stoplog was not running is not noticed.
- **It sees the definition a request states,** never what the tool does behind it.
- A tool whose description changes on every request, because a date or a name is written into it, is reported seven times and then left alone. `WATCH_TOOL_DEFINITIONS=false` turns the check off.

#### What a blocked agent gets

By default a block is an API error: a `403` with `"type": "stoplog_policy_block"` and `"code": "permission_denied"`, or an error event in a stream. Your SDK raises it, and an agent that doesn't catch it stops there.

```bash
ON_BLOCK=message
```

With `ON_BLOCK=message` a block is an ordinary answer instead: an assistant message with no tool calls, in which a text that starts with `[Stoplog]` says what was stopped and why. Text the model had already written stays in front of it. The agent ends its turn and hands that text to its user, and the model reads it on the next turn and can try something else.

```
[Stoplog] A tool call in this answer was blocked, so none of the answer's tool calls ran. Reason: call limit exceeded on send_email (call 6 to send_email in this session; the limit is 5)
```

- **Nothing more gets through.** When one tool call of an answer is blocked, all tool calls of that answer are removed.
- **Chat Completions and Anthropic Messages only,** streamed or not. For the Responses API, whose conversation is kept at the provider, and for any answer Stoplog can't rewrite safely, the block stays an error.
- **A refused request is answered the same way:** a session over its token budget or caught in a loop gets the message as the model's answer, and the request never reaches the provider.
- **Your agent sees no error,** so look for `[Stoplog]` in an answer, or at the record and the console, to know that a block happened.

Two of the types are about the limits of checking itself. Add `detection_skipped` to refuse traffic a check could not finish in time, instead of letting it through: without it, a conversation that is already very long when Stoplog first meets it is not checked on that request. A streamed tool call too large to hold is refused whenever any argument finding (or `oversized_tool_call` itself) is fail-closed. With `repeated_action` fail-closed, that goes for calls to the tools in `NO_REPEAT` only.

---

## Quick start

**Download**

Get the archive for your platform from the [latest release](https://github.com/o7k7/stoplog/releases/latest), unpack it, and run:

```bash
UPSTREAM_URL=https://api.openai.com ./stoplog
```

`stoplog help` lists the main settings and `stoplog version` prints the version. Each release has a `checksums.txt` with the SHA-256 of every archive.

Then open <http://127.0.0.1:8889> in a browser. That is the [console](#the-console): it shows every tool call your agents make, as they make them.

Releases after v0.13.0 also have an SBOM for each archive (`.cdx.json`, in CycloneDX format) and a signed statement of which commit and workflow built them. The container image carries both with it. Check the statement with the [GitHub CLI](https://cli.github.com):

```bash
gh attestation verify <archive> --repo o7k7/stoplog
gh attestation verify oci://ghcr.io/o7k7/stoplog:latest --repo o7k7/stoplog
```

**Docker**

```bash
docker run --rm \
  -e UPSTREAM_URL=https://api.openai.com \
  -e TOOL_ALLOWLIST=read_file,http_get \
  -e FAIL_CLOSED_TYPES=unauthorized_tool \
  -e CONSOLE_ADDR=:8889 \
  -p 127.0.0.1:8888:8888 \
  -p 127.0.0.1:8889:8889 \
  ghcr.io/o7k7/stoplog:latest
```

The two lines with 8889 make the console reachable from your machine, and only from it.

**With Go**

```bash
go install github.com/o7k7/stoplog/cmd/stoplog@latest
UPSTREAM_URL=https://api.openai.com stoplog
```

**From source**

```bash
git clone https://github.com/o7k7/stoplog
cd stoplog
make build
UPSTREAM_URL=https://api.openai.com ./bin/stoplog
```

**Point your agent at it**

```python
# OpenAI Python SDK
from openai import OpenAI
client = OpenAI(base_url="http://localhost:8888/v1", api_key="your-key")

# Anthropic Python SDK
import anthropic
client = anthropic.Anthropic(base_url="http://localhost:8888", api_key="your-key")
```

That's it. No code changes to your agent. Every provider that speaks OpenAI or Anthropic wire format works.

**Check that your limits hold**

```bash
TOOL_ALLOWLIST=read_file FAIL_CLOSED_TYPES=unauthorized_tool,path_traversal stoplog test
```

`stoplog test` reads the same settings as the proxy, tries fake bad calls against them, and shows which are blocked, which are only logged, and which checks are off:

```
  ok       normal tool call
  BLOCKED  tool that is not on the allowlist     unauthorized_tool
  LOGGED   shell command hidden in an argument   shell_metacharacters
  BLOCKED  path to a system file                 path_traversal
  ...
```

It also names settings that do nothing, such as a misspelled type in `FAIL_CLOSED_TYPES`. It needs no API key, sends nothing to your provider, and writes nothing to `EVENTS_FILE` or the control plane. If `CONTROLPLANE_URL` is set, it tests the policy stored there. The exit code is 0 when every setting does what it says, 1 when one doesn't, and 2 when the test could not run, so it can run in CI.

---

## Configuration

All policy is configured via environment variables. A control plane (proprietary, see below) can override these per tenant at runtime.

```bash
# Optional — both have defaults shown
UPSTREAM_URL=https://api.openai.com      # or https://api.anthropic.com (default: https://api.openai.com)
SIDECAR_ADDR=127.0.0.1:8888               # listen address (default: this machine only; ":8888" for all interfaces)
CONSOLE_ADDR=127.0.0.1:8889               # address of the console (default: this machine only; "off" for no console)

# Tool allowlist
TOOL_ALLOWLIST=read_file,http_get         # comma-separated; empty = unrestricted
ALLOWED_DOMAINS=api.example.com           # comma-separated; empty = flag raw IPs only

# Per-role grants  (needs the Pro build, the free one ignores it; supervisor may read+post, worker may only read)
AGENT_ROLE_GRANTS=supervisor:read_file,http_post;worker:read_file

# Cost / loop limits  (0 = disabled)
TOKEN_BUDGET=100000
LOOP_THRESHOLD=4
MAX_FANOUT=10

# Limits on actions  (calls per session; a target is a tool, @label, or * for every tool)
CALL_LIMITS=send_email:5;@changes:20;*:200

# Calls a session may not make twice with the same arguments  (a tool, or @label)
NO_REPEAT=create_refund,@sends

# Tools that run shell commands  (empty = go by name: bash, shell, run_command, ...)
SHELL_TOOLS=bash,run_job

# What your tools do  (used by CALL_LIMITS and NO_REPEAT, and by more checks in the Pro build)
#   outside = reads content other people wrote    private = reads secrets or private data
#   changes = writes, deletes, runs or pays       sends   = can send data out
TOOL_LABELS=fetch_page:outside;read_crm:private;send_email:sends

# Tools that may still change or send things after the agent has read outside content  (needs the Pro build, the free one ignores it)
ALLOWED_AFTER_OUTSIDE=reply_email

# Custom argument patterns  (type:severity:regex, semicolon-separated)
CUSTOM_ARG_PATTERNS=ssn_leak:high:\d{3}-\d{2}-\d{4};api_key:critical:sk-[a-zA-Z0-9]{20,}

# Blocking  (fail-open by default; list finding types to make fail-closed)
FAIL_CLOSED_TYPES=unauthorized_tool,path_traversal,shell_metacharacters

# Tokens one end user (X-Stoplog-User) may use in a day, across all their sessions  (unset = no budget)
USER_TOKEN_BUDGET=50000

# Report a tool whose description or parameters changed since Stoplog first saw it  (on by default)
WATCH_TOOL_DEFINITIONS=true

# Read every request's whole conversation again, as Stoplog did up to v0.12.0  (off by default; the decisions are the same either way)
REREAD_HISTORY=false

# What the agent gets on a block  (error = an API error, the default; message = an ordinary answer that says why)
ON_BLOCK=error

# Injection stripping  (needs the Pro build, the free one ignores it; rewrites matching tool-result content before forwarding)
STRIP_INJECTION=false

# Telemetry  (optional; ships findings to a control plane)
CONTROLPLANE_URL=
CONTROLPLANE_API_KEY=

# Findings file  (optional; one JSON object per line, with or without a control plane)
EVENTS_FILE=./stoplog-events.jsonl
```

The sidecar has no login of its own. It listens on `127.0.0.1` by default; set `SIDECAR_ADDR=:8888` to accept connections from other hosts only on a network you trust. The Docker image sets that itself, since a container is not reachable otherwise.

Without a control plane, findings go to the sidecar's log and, if `EVENTS_FILE` is set, to that file (rotated to `<file>.1` at 32 MB):

```bash
tail -f stoplog-events.jsonl | jq 'select(.severity == "high")'
```

### The record of what your agent did

Findings say what went wrong. The record says what happened, also when nothing went wrong: every tool call the model asked for and whether it was allowed, flagged or blocked, every answer of the model with its token counts, and every request Stoplog refused.

```bash
RECORD_DIR=/var/lib/stoplog/record    # keep the record in files here; unset = in memory only
RECORD_RETENTION_DAYS=30              # delete files older than this (default 30, 0 = keep)
RECORD_ARGUMENTS=false                # true = also record the start of each argument's value, masked
```

One JSON object per line, one file per day:

```json
{"seq":41,"time":"2026-12-22T13:14:24Z","kind":"tool_call","session":"auto-d825…","tool":"send_email","call_id":"call_61a8…","source":"answer","args":[{"name":"body","size":41},{"name":"to","size":18}],"decision":"blocked","findings":[{"type":"call_limit_exceeded","severity":"high","detail":"call 6 to send_email in this session; the limit is 5"}],"prev":"e7fcf625…"}
{"seq":42,"time":"2026-12-22T13:14:25Z","kind":"model_call","session":"auto-d825…","model":"gpt-4o","tokens":{"input":50,"output":50,"total":100},"prev":"aa9130b1…"}
```

- **What is left out by default:** argument values. Only their names and sizes are recorded, because values are where personal data and secrets are. With `RECORD_ARGUMENTS=true` the first 200 bytes of each value are kept, with email addresses, card-like numbers and keys masked.
- **Tamper evidence:** each line carries the hash of the line before it. `stoplog verify` checks the chain and the numbering and says where they first break. It shows a changed, removed or added line. It can't show whether the newest lines were cut off, and it does not stop someone who rewrites every later line.
- **It never slows a request down:** entries are written from a goroutine of their own, and when they arrive faster than they can be written they are dropped, not waited for.
- **Limits:** a tool call is recorded when the model asks for it, so a call the agent makes on its own is not in it. A streamed answer has token counts only if the request asked the provider for them.

### The console

Stoplog serves a page that shows the record, at <http://127.0.0.1:8889> unless `CONSOLE_ADDR` says otherwise. It needs nothing else to be installed or running.

![A session in the console: five emails allowed, the sixth blocked by a call limit](docs/console.png)

- **Sessions:** every session with its agent role, its tool calls, and how many were flagged or blocked. A session opens into its calls in order, each with its argument names and sizes and, where a check reported or stopped it, the reason.
- **Tools:** every tool your agents called, how often, in how many sessions, when last, and what `TOOL_LABELS` says it does.
- **Tokens:** tokens per day, per agent role and, when your agent sends `X-Stoplog-User`, per user, as the provider reported them. With `USER_TOKEN_BUDGET` set, also what each user has used of today's budget.
- **Suggestions:** settings worked out from the record, ready to copy. See below.

The page reads the record every five seconds. It only reads: no setting or policy can be changed from it.

- **What it counts:** the newest 10,000 entries, which Stoplog holds in memory. With `RECORD_DIR` set they are read back from the files at the start, so a restart does not empty the page. Without it the page starts empty after every restart.
- **It has no login.** By default it answers on this machine only, and only to requests addressed to `localhost` or `127.0.0.1`. `CONSOLE_ADDR=:8889` makes it reachable from other hosts: do that only on a network where everyone may read what your agents did, or put a proxy with a login in front of it. In a container, publish the port to `127.0.0.1` as in the Docker command above.
- **`CONSOLE_ADDR=off`** starts no console. If the address is already in use, Stoplog logs that and runs without the console.

### Settings from the record

You don't have to know every tool name and a sensible limit in advance. Run your agents through Stoplog for a while, then open **Suggestions** in the console: it proposes settings from what the agents did.

![The Suggestions page: three settings to copy, and where each value comes from](docs/console-suggestions.png)

- **What it goes by:** the sessions in which nothing was flagged or blocked. A session that went wrong is what the settings should stop, so it is left out.
- **`TOOL_ALLOWLIST`:** the tools called in those sessions. Tools seen only elsewhere are listed apart with the reason, for you to add or leave off.
- **`CALL_LIMITS`:** twice the most calls seen in one session, at least 20 for all tools together. A tool gets a limit of its own, at least 5, when `TOOL_LABELS` says it changes something or sends data out.
- **`TOKEN_BUDGET`:** three times the largest session.
- **What it would have reported:** the page counts which sessions in the record go past the suggested settings, so you see what they catch before you use them.

The settings only report until `FAIL_CLOSED_TYPES` names what to block; the page gives that line too. Two things to keep in mind:

- The suggestion allows what your agents did while nothing was flagged, whether or not that was right. Read it before you use it.
- A few sessions are little to go by, and the page says so below twenty. A week of ordinary work gives a better picture.

Stoplog never applies a suggestion itself. It does not suggest `ALLOWED_DOMAINS`, because the record holds no addresses.

### Request headers (set by your agent framework)

| Header | Purpose |
|---|---|
| `X-Stoplog-Session` | Groups requests into one conversation for loop/budget tracking. Optional: without it, the sidecar recognises a conversation by its caller and first user message |
| `X-Stoplog-Parent-Session` | Marks a sub-agent session; enables fan-out tracking |
| `X-Stoplog-Agent-Role` | Declares the agent's role for per-role tool grant checks (Pro build only) |
| `X-Stoplog-User` | Says which of your users the agent is working for. The record and the console then show it per session, and tokens per user |

`X-Stoplog-User` is whatever your agent sends: a customer number, an account id, an address. Stoplog can't check it, never forwards it to the provider, and keeps at most 128 characters of it. If the record should say "the same person" without saying who, set a secret:

```bash
USER_ID_KEY=some-long-random-secret
```

Stoplog then keeps a keyed hash of each id (`u-3f9a…`) in place of the id itself. The same user gets the same hash for as long as the key stays the same, and without the key the hash can't be traced back to the id. Two users who start a conversation with the same words are also told apart by this header when no session header is set.

---

## What it costs, and what it works with

**About a quarter of a millisecond per request.** With 100 and with 1,000 agents sending at once, Stoplog added 0.2 to 0.3 ms until the first word of an answer (0.4 to 0.8 ms for the slowest 1%) and about 0.1 ms to each streamed chunk. It used 0.2 processor cores and 60 to 70 MB for 100 agents.

A long conversation costs hardly more than a short one, because only what a request adds to it is read: 0.4 ms for a conversation of 200 kB and 0.9 ms for 1 MB. The exception is the first request of a conversation that is already long, when Stoplog is started in the middle of it or the policy has changed: from about 650 kB on, that one check does not finish in its 8 ms, and the request passes unchecked unless `detection_skipped` is set to block. [How this was measured, the full tables and what they do not cover](docs/benchmarks.md); `make bench` repeats it on your machine.

**Checked with the clients people build agents with.** Each is run against Stoplog with its real library: answers arrive, tokens are counted, tool calls are recorded, and a call that is not allowed does not run.

| Client | APIs |
|---|---|
| OpenAI library (Python, Node) | Chat Completions, Responses |
| Anthropic library (Python, Node) | Messages |
| LangGraph | Chat Completions, Messages |
| CrewAI | Chat Completions |
| OpenAI Agents SDK | Responses, Chat Completions |
| Vercel AI SDK | Responses, Chat Completions |

[Versions, what each client raises on a block, and what is not checked](docs/compatibility.md); `make compat` repeats it.

---

## How it works

```
                    ┌─────────────────────────────────────────┐
                    │                 Stoplog                 │
                    │                                         │
request ──────────► │  Detect()  ──► policy checks ─► block? │──► upstream
                    │   (8ms)                                 │
                    │                                         │
response ◄────────  │  Inspect() ◄── policy checks ◄─ block? │◄── upstream
(non-streaming)     │   (8ms)                                 │
                    │                                         │
streaming response  │  text events ──► straight through       │◄── upstream
                    │  tool-call events ─► held ─► Inspect()  │
                    │  tap ──► CostSink (async)               │
                    │          ↳ token accounting             │
                    └─────────────────────────────────────────┘
```

Three extension points, all implemented by `detect.ProxyDetector`:

1. **Request path** (`Detect`) — runs before forwarding, bounded by 8 ms. Sees tool calls echoed back as conversation history. This is inherently forensic for already-executed calls; it prevents the *next* call when a session is over budget or looping. Every request carries the whole conversation again, so each tool call is counted and reported once per session, the first time it appears; a call that is blocking stays blocking for as long as it is in the history. Only what a request adds to its conversation is read: Stoplog keeps a hash of each message it has read and what it found there, so a check takes the same time however long the conversation has become (`REREAD_HISTORY=true` reads everything every time, as Stoplog did up to v0.12.0). Chat Completions, Responses API and Anthropic Messages requests are all read, including messages whose content is a list of parts (images).

2. **Response path** (`Inspect`) — the one place a tool call can be inspected *before* the agent executes it. Scoped to pure-function checks (allowlist, arg scanning, quarantine) that are safe to run twice. Non-streaming responses are checked whole.

3. **Streaming responses** — text streams through chunk by chunk, each about 0.1 ms later than without Stoplog. Once a tool call starts, its events are held back until the stream ends, assembled, and run through the same `Inspect` (an agent can't execute a tool call before its arguments are complete, so this costs it nothing). A blocked call never reaches the agent: it gets an SSE error event instead, which the OpenAI and Anthropic SDKs raise as an API error, or with `ON_BLOCK=message` a text that says why, after which the stream ends normally. The stream is also tapped asynchronously (sliding 256 KB window) so token usage is credited to the session.

Both response paths read OpenAI Chat Completions (`tool_calls`, for functions and custom tools, and legacy `function_call`), the OpenAI Responses API (client-side `*_call` items such as `function_call`, `local_shell_call`, `computer_call`, `custom_tool_call`), and Anthropic Messages (`tool_use`). The format is recognized from the response itself, so an OpenAI-compatible gateway in front of either provider works too. Tool calls the provider executes itself (web search, code interpreter, hosted MCP) are not checked: by the time they reach the sidecar they have already run.

---

## Tier 1 vs Tier 2 detection

This repo contains **Tier 1** only — the commodity checks every deployment needs out of the box: allowlist enforcement, argument scanning, token/loop/fan-out budgets. These are name- and policy-based, safe to publish because they carry no proprietary signature logic.

**Tier 2** — behavioral detection (indirect prompt injection, privilege escalation, chained data-exfiltration, suspicious tool sequencing) — is a closed-source plugin that implements the `Tier2Detector` interface defined in [`detect/tier2.go`](detect/tier2.go). The open-source build passes `nil` here; a private Pro build wires in the real implementation. The program itself is the package [`cli`](cli/cli.go), so such a build is the same program with its detector added: `cli.Run(cli.Build{Tier2: …})` gives it every setting, the record, the console and the subcommands of the open-source build. Detection stays in-process (not a network call to a control plane) because it must share the 8 ms budget and must fail open on timeout.

---

## How it compares

**The gap Stoplog fills:** a compiled, zero-dependency transparent proxy that inspects tool call arguments at the structured JSON level, with in-process detection and no data egress, and that works for any agent regardless of language or framework.

---

## Building

```bash
make build          # ./bin/stoplog
make test           # go test ./...
make lint           # gofmt + go vet
make bench          # the delay Stoplog adds, measured on this machine
make compat         # real client libraries through Stoplog (needs Docker)
make docker-build-sidecar
make release-build VERSION=v0.1.0   # every release archive, into ./dist
```

Requires Go 1.26+. No other dependencies.

---

## License

Apache 2.0 — Copyright 2026 Orhun Kupeli. See [LICENSE](LICENSE).
