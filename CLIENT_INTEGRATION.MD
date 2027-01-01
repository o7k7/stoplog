# Stoplog Client Integration Guide

This document is for engineers integrating their own agent application with a
running Stoplog sidecar. It covers how to point your agent at the
sidecar, what headers and policy controls are available, and what behavior
to expect (especially around failure modes and streaming).

If you haven't deployed the sidecar/control plane yet, see the Quick Start
in this doc's last section, or `IMPLEMENTATION.MD` for architecture.

## 1. How it works

Stoplog is a transparent reverse proxy. Your agent talks to it exactly as
it would talk to OpenAI or Anthropic directly — same paths, same request/
response bodies, same streaming behavior. The only change on your end is the
base URL.

```
Your Agent  --(OPENAI_BASE_URL / ANTHROPIC_BASE_URL)-->  Stoplog Sidecar  -->  api.openai.com / api.anthropic.com
```

The sidecar forwards your `Authorization` header (your real provider API
key) through unmodified — Stoplog never sees or stores your upstream
provider credentials beyond the lifetime of the request.

## 2. Pointing your agent at the sidecar

Set your provider SDK's base URL to wherever the sidecar is listening
(default `http://localhost:8888` in local dev). Everything else about your
integration — model names, request bodies, streaming — stays the same.

### OpenAI SDK (Python)

```python
from openai import OpenAI

client = OpenAI(
    api_key="sk-...",                      # your real OpenAI key, unchanged
    base_url="http://localhost:8888/v1",   # was https://api.openai.com/v1
)
```

### OpenAI SDK (Node)

```js
import OpenAI from "openai";

const client = new OpenAI({
  apiKey: "sk-...",
  baseURL: "http://localhost:8888/v1",
});
```

### Anthropic SDK (Python)

```python
from anthropic import Anthropic

client = Anthropic(
    api_key="sk-ant-...",
    base_url="http://localhost:8888",
)
```

### LangChain / other frameworks

Any framework that respects `OPENAI_BASE_URL` / `ANTHROPIC_BASE_URL` (or an
equivalent `base_url` constructor argument) works without code changes:

```bash
export OPENAI_BASE_URL=http://localhost:8888/v1
export ANTHROPIC_BASE_URL=http://localhost:8888
```

### Raw HTTP / curl

```bash
curl http://localhost:8888/v1/chat/completions \
  -H "Authorization: Bearer $OPENAI_API_KEY" \
  -H "Content-Type: application/json" \
  -d '{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}]}'
```

Note one sidecar instance forwards to a single upstream (`UPSTREAM_URL`).
If your agent calls both OpenAI and Anthropic, run two sidecar instances
(one per `UPSTREAM_URL`) and point each SDK at the matching one.

## 3. Streaming

SSE streaming (`stream: true`) works unmodified — text tokens reach your
client as soon as the upstream emits them. Tool calls are the exception:
once the model starts a tool call, the sidecar holds back the rest of the
stream until it ends, checks the complete tool calls against your policy,
then releases them unchanged. An agent that runs tools after the response
completes (the usual case) sees no delay, since a tool call can't run
before its arguments are complete. A UI that renders tool arguments as
they stream will see them appear all at once at the end instead.

This covers Chat Completions, the Responses API and Anthropic Messages,
streamed or not. While a long tool call is held, the sidecar sends an SSE
comment line every 15 seconds so idle timeouts in load balancers and HTTP
clients don't cut the connection; SSE parsers ignore comments.

There is a limit to what is held: 4 MiB of arguments, and 4 MiB of memory for
the events they come in, which are kept compressed. A provider that wraps
every few characters in an event of its own can reach the second from about
500 KB of arguments on. Past the limit, a tool call is checked on what arrived
(its name, so allowlists and quarantine still apply) and then released, rather
than buffered without end. It is refused instead if your policy blocks on
something only its arguments could show: an argument finding such as
`path_traversal`, a repeat of a tool in `NO_REPEAT`, or `oversized_tool_call`
itself.

If a streamed tool call is blocked (see section 6), the held events are
dropped and the stream ends with an error event instead, so the tool call
never reaches your agent. The official SDKs raise it like any API error:
`openai.APIError` (OpenAI, Python and Node), `anthropic.APIStatusError`
(Anthropic Python) or `anthropic.APIError` (Anthropic Node). The message
contains `request blocked by Stoplog policy`. The error's body has
`"type": "stoplog_policy_block"` and `"code": "permission_denied"`; the
code is there so that a client which decides from an error's fields
whether to send the request again (the Vercel AI SDK does) does not.
What each of the clients Stoplog is checked with raises is listed in
[docs/compatibility.md](docs/compatibility.md).

The sidecar always talks to your client uncompressed (it drops your
`Accept-Encoding` and negotiates compression with the provider itself), so
it can read every response it checks.

## 4. Headers Stoplog understands

These are optional. Without them, detection still runs, but with coarser
session attribution.

| Header | Purpose | Default if absent |
|---|---|---|
| `X-Stoplog-Session` | Stable ID for one agent session/conversation. Used for loop detection, token budgets, taint tracking. | Derived from your API key and the conversation's first user message, so each conversation is its own session with no work on your side. Two conversations that open with the same message share one, and a client that drops its oldest messages starts a new one; set the header if either matters to you. Set it as well if your agent sends `previous_response_id` (Responses API) instead of the conversation: requests without a user message all count as one session per API key. |
| `X-Stoplog-Parent-Session` | Set when your agent spawns a sub-agent, with the value being the spawning session's ID. Enables fan-out/privilege-handoff tracking. | Fan-out and handoff checks are skipped. |
| `X-Stoplog-Agent-Role` | Declares which role (e.g. `supervisor`, `worker`) is making this call, matched against `RoleGrants` in policy. | Role-grant checks are skipped (unrestricted). |
| `X-Stoplog-User` | Says which of your users this request is made for: a customer number, an account id, an address. Recorded with every tool call and every answer, shown per session in the console, and used to count tokens per user. The sidecar can't check it, never forwards it to the provider and keeps at most 128 characters. With `USER_ID_KEY` set, a keyed hash is kept in its place. | Nothing is recorded about who the agent worked for. |

**Recommendation:** if your agent framework supports multi-agent handoffs,
set `X-Stoplog-Session` to a UUID you generate per conversation (not per
HTTP request), and set `X-Stoplog-Parent-Session` + `X-Stoplog-Agent-Role`
whenever one agent spawns or delegates to another. This is what makes loop
detection, fan-out limits, and privilege-escalation checks effective.

## 5. Declaring policy

Policy controls what your agent is authorized to do. There are two ways to
set it; the control-plane policy (web console / API) always wins once it's
been fetched successfully — env vars are only the bootstrap default.

### Option A — environment variables (bootstrap / no control plane)

Set on the sidecar process:

| Variable | Format | Meaning |
|---|---|---|
| `TOOL_ALLOWLIST` | `tool_a,tool_b` | Tools your agent is authorized to call. Unset = no restriction (log-only). |
| `ALLOWED_DOMAINS` | `api.example.com,internal.svc` | Domains tool-output URLs are allowed to reference. Unset = only raw-IP hosts are flagged. |
| `AGENT_ROLE_GRANTS` | `supervisor:read_file,http_post;worker:read_file` | Per-role tool grants, checked against `X-Stoplog-Agent-Role`. Pro build only: the free build ignores it. |
| `TOOL_LABELS` | `fetch_page:outside;read_crm:private;send_email:sends` | What your tools do: `outside` reads content other people wrote, `private` reads secrets or private data, `changes` writes, deletes, runs or pays, `sends` can send data out. A tool can have several, separated by commas. `CALL_LIMITS` and `NO_REPEAT` can refer to a label; the other checks that use labels are Pro build only. |
| `ALLOWED_AFTER_OUTSIDE` | `reply_email,save_draft` | Exceptions to `action_after_outside_content`: once a session has used a tool labelled `outside`, a call to a tool labelled `changes` or `sends` is reported, and with that type in `FAIL_CLOSED_TYPES` it is blocked before the agent gets it. Tools listed here stay usable. Pro build only: the free build ignores it. |
| `TOKEN_BUDGET` | integer, default `100000` | Per-session prompt+completion token ceiling. `0` disables. |
| `LOOP_THRESHOLD` | integer, default `4` | Repeats of the same (tool, args) hash before flagging a recursive loop. `0` disables. A call is counted when your agent sends it back as history, so the call that reaches the threshold has already reached your agent; with `recursive_loop` in `FAIL_CLOSED_TYPES`, the next request is refused. For an action that must not run twice (a refund, an email, a deploy), use `NO_REPEAT`, which stops the call before your agent gets it. |
| `MAX_FANOUT` | integer, default `10` | Max sub-agents a session may spawn (via `X-Stoplog-Parent-Session`). `0` disables. |
| `CALL_LIMITS` | `send_email:5;@changes:20;*:200` | Most calls one session may make to a tool, to every tool with a label (`@changes`), or to tools altogether (`*`). The next call is reported as `call_limit_exceeded`. With that type in `FAIL_CLOSED_TYPES`, it is blocked in the model's answer, before your agent can run it; if several tool calls arrive in one answer and one of them is over, the whole answer is refused. Counts are per session and do not reset. Unset = no limit. |
| `NO_REPEAT` | `create_refund,@sends` | Tools, or labels from `TOOL_LABELS`, whose calls a session may not make twice with the same arguments. The second one is reported as `repeated_action`. With that type in `FAIL_CLOSED_TYPES`, it is blocked in the model's answer, before your agent can run it, together with any other tool call of that answer. The sidecar can't tell whether the first call worked, and a call with a changed argument is another call. Built-in tools of the Responses API that state no `action` (`apply_patch`, for example) are not covered. Set `X-Stoplog-Session` if separate runs start with the same message, or they count as one session, and if your agent sends `previous_response_id` instead of the conversation. A repeat that has already reached your agent is reported, and the conversation goes on. `*` is not accepted. Unset = off. |
| `FAIL_CLOSED_TYPES` | `token_budget_exceeded,recursive_loop` | Finding types that **block** the request instead of just logging. Empty = fully fail-open (the default — nothing is ever blocked unless you opt in). |
| `USER_TOKEN_BUDGET` | integer, unset = no budget | Tokens one end user may use in a calendar day, across all sessions that carry the same `X-Stoplog-User`. The answer that reaches it is reported once as `user_token_budget_exceeded`; with that type in `FAIL_CLOSED_TYPES`, the user's next requests are refused until midnight. One budget for every user. A request without the header is not counted. Counts are in memory, and are read back from the record at start when `RECORD_DIR` is set. This is the sidecar's own setting: a control plane's policy does not change it. |
| `WATCH_TOOL_DEFINITIONS` | `true`/`false`, default `true` | Report `tool_definition_changed` when a request offers the model a tool under a known name with a description or parameters the sidecar has not seen for it. Reported once per change, without quoting the description. With that type in `FAIL_CLOSED_TYPES` the request is refused and the first definition seen stays the one that counts until the sidecar restarts. What it knows is kept in memory. |
| `REREAD_HISTORY` | `true`/`false`, default `false` | Read and check every request's whole conversation again, as was done up to v0.12.0. By default the sidecar reads only what a request adds to its conversation and keeps what it found about the rest, so a check takes the same time however long the conversation is; the decisions are the same either way. Set it to `true` only if you doubt that. |
| `USER_ID_KEY` | any secret string | Keep a keyed hash (`u-` and 16 hex digits) of each `X-Stoplog-User` value in place of the value itself. The same user keeps the same hash while the key stays the same; change the key and every user gets a new one. Unset = the value is kept as sent. |
| `ON_BLOCK` | `error` (default) or `message` | What your agent gets when the sidecar blocks: an API error, or an ordinary assistant message without tool calls, with a text marked `[Stoplog]` that says why (section 6). Any other value stops the sidecar at start. |
| `STRIP_INJECTION` | `true`/`false`, default `false` | Neutralize detected prompt-injection content in tool results before it reaches the model, rather than only flagging it. Pro build only: the free build ignores it. |

### Option B — control plane API / web console

`PUT` a JSON policy document, authenticated with your control-plane API key:

```bash
curl -X PUT http://localhost:9090/v1/policy \
  -H "Authorization: Bearer $CONTROLPLANE_API_KEY" \
  -H "Content-Type: application/json" \
  -d '{
    "allowed_tools": ["read_file", "http_get"],
    "allowed_domains": ["api.example.com"],
    "token_budget": 50000,
    "loop_threshold": 4,
    "max_fanout": 5,
    "role_grants": {"supervisor": ["read_file", "http_post"], "worker": ["read_file"]},
    "fail_closed_types": ["token_budget_exceeded"],
    "strip_injection": true
  }'
```

```bash
curl http://localhost:9090/v1/policy \
  -H "Authorization: Bearer $CONTROLPLANE_API_KEY"
```

The sidecar polls the control plane and picks up policy changes without a
restart. The same thing can be done through the web console's Policy page
instead of raw API calls.

`quarantined_tools` in the returned policy is read-only from your side — the
control plane's correlation pass populates it automatically when a tool
repeatedly triggers a confirmed-bad behavioral finding, and always blocks
regardless of your other policy settings. Clear a false positive by editing
it from the policy editor.

## 6. Failure behavior — what to expect

- **Detection never breaks your agent.** Synchronous detection has an 8ms
  budget; if it doesn't finish in time, or the detector hangs/crashes, the
  request is forwarded anyway (fail-open). Blocking only happens for finding
  types you've explicitly opted into via `FAIL_CLOSED_TYPES`, or for
  `quarantined_tools`.
- **A blocked request** gets refused by the sidecar before reaching the
  upstream provider — your SDK will see this as an HTTP error, not a
  provider-shaped response. Check the response status/body if you've
  enabled any fail-closed types.
- **A blocked tool call in a response** is never delivered to your agent.
  Non-streaming: the response is replaced with a `403`. Streaming: the
  status was already `200`, so the stream ends with an error event
  instead (section 3). Either way your SDK raises an error.
- **With `ON_BLOCK=message` a block is an answer, not an error.** A refused
  request and a blocked tool call both reach your agent as an ordinary
  assistant message with no tool calls. The sidecar's text starts with
  `[Stoplog]` and says what was stopped and why; it follows whatever text
  the model had already written, and a stream ends normally. When one tool
  call of an answer is blocked, all tool calls of that answer are removed.
  This covers Chat Completions and Anthropic Messages. The Responses API,
  and any answer the sidecar can't rewrite safely, still get the error
  described above. Your SDK raises nothing in this mode, so check for the
  `[Stoplog]` marker if your code needs to know.
- **A dead upstream provider** (network failure, outage) is a genuine
  failure, not a detection decision — your client gets a `502 Bad Gateway`
  rather than a silently fabricated success.

## 7. Querying findings

Findings (and raw event history) are queryable per session from the control
plane, with an **admin** key:

```bash
curl "http://localhost:9090/v1/events?session_id=<your-session-id>&limit=50" \
  -H "Authorization: Bearer $CONTROLPLANE_ADMIN_KEY"
```

Control plane keys have a role. The key a sidecar runs with can send
findings and read the policy, and nothing else: it sits on every machine
that runs an agent, so it cannot read findings or change the policy it is
there to enforce. Reading findings and changing policy or integrations
takes an admin key, which is also what you sign in to the web console with.
A query returns at most 1000 events.

Or use the web console's threat feed / investigation UI, which polls this
same endpoint.

## 8. Forwarding findings to your own tools

Configure Slack/Datadog/generic-webhook forwarding once per tenant via the
control plane (or the web console's Integrations page):

```bash
curl -X PUT http://localhost:9090/v1/forwarding \
  -H "Authorization: Bearer $CONTROLPLANE_ADMIN_KEY" \
  -H "Content-Type: application/json" \
  -d '{
    "slack_webhook_url": "https://hooks.slack.com/services/...",
    "datadog_api_key": "...",
    "datadog_site": "datadoghq.com",
    "generic_webhook_urls": ["https://your-siem.example.com/ingest"]
  }'
```

High and critical findings ingested for your tenant are fanned out to all
configured destinations, best-effort, without affecting the request path.
Findings that say the same thing (same type, tool and session) arrive as
one message with a count, and a tenant gets at most 30 alerts a minute; the
threat feed always has everything.

Destinations must be public HTTPS addresses unless whoever runs the control
plane has allowed private ones, and `datadog_site` must be one of Datadog's
sites. Webhook URLs and the Datadog key are secrets: reading the config back
shows them shortened (`https://hooks.slack.com/…a1B2`), and sending a
shortened value back unchanged keeps the stored one.

## 9. Local quick start (for testing your integration)

```bash
make env          # writes .env with generated secrets
# edit .env: set TOOL_ALLOWLIST, UPSTREAM_URL as needed
make compose-up
```

This starts Postgres, the control plane (`:9090`), the sidecar (`:8888`),
and the web console (`:3000`), all reachable from this machine only. Sign in
to the console with `CONTROLPLANE_ADMIN_KEY` from `.env`. Point your agent's `OPENAI_BASE_URL` /
`ANTHROPIC_BASE_URL` at `http://localhost:8888` and you're integrated.

## 10. Current limitations to plan around

- One sidecar instance assumes one upstream provider and holds session state
  (loop/fanout/taint counters) in memory — running multiple sidecar replicas
  behind a load balancer for the same tenant will give inconsistent
  enforcement unless you ensure session affinity. Single-instance deployment
  is the supported configuration today.
- Policy is scoped per control-plane API key (tenant), not per individual
  agent. If you need different tool budgets for different agents, issue a
  separate API key per agent.
- Telemetry ships as Stoplog's own JSON event shape, not OpenTelemetry
  spans — if you need OTel-native ingestion into an existing collector, use
  the generic webhook forwarder as a bridge for now.
