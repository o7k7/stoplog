# Clients Stoplog is checked with

Stoplog is a proxy, so in principle it works with any client that lets you change the provider's address. This page lists the clients that are actually run against it, and what happens with each.

The table is produced by `./compat/run.sh`. It puts each client's real library through the same cases, against a scripted model, first directly and then through Stoplog.

## Results

Checked on 25 December 2026, with Stoplog built from the commit that added this page (after v0.11.0). Every cell covers a plain answer and a streamed one.

| Client | Version | Speaks | Answers arrive | Tokens counted | Tool calls recorded | A call that is not allowed | The same with `ON_BLOCK=message` |
| --- | --- | --- | --- | --- | --- | --- | --- |
| OpenAI library, Python | openai 3.76.1 | Chat Completions | yes | yes | yes | stopped, with an error | stopped, with Stoplog's text |
| OpenAI library, Python | openai 3.76.1 | Responses | yes | yes | yes | stopped, with an error | stopped, with an error |
| Anthropic library, Python | anthropic 2.25.0 | Messages | yes | yes | yes | stopped, with an error | stopped, with Stoplog's text |
| LangGraph, Python | langgraph 1.3.6, langchain-openai 1.8.11 | Chat Completions | yes | yes | yes | stopped, with an error | stopped, with Stoplog's text |
| LangGraph, Python | langgraph 1.3.6, langchain-anthropic 1.9.3 | Messages | yes | yes | yes | stopped, with an error | stopped, with Stoplog's text |
| CrewAI, Python | crewai 1.15.54 | Chat Completions | yes | yes | yes | stopped, with an error | stopped, with Stoplog's text |
| OpenAI Agents SDK, Python | openai-agents 0.30.0 | Responses | yes | yes | yes | stopped, with an error | stopped, with an error |
| OpenAI Agents SDK, Python | openai-agents 0.30.0 | Chat Completions | yes | yes | yes | stopped, with an error | stopped, with Stoplog's text |
| OpenAI library, Node | openai 7.82.1 | Chat Completions | yes | yes | yes | stopped, with an error | stopped, with Stoplog's text |
| OpenAI library, Node | openai 7.82.1 | Responses | yes | yes | yes | stopped, with an error | stopped, with an error |
| Anthropic library, Node | @anthropic-ai/sdk 1.25.0 | Messages | yes | yes | yes | stopped, with an error | stopped, with Stoplog's text |
| Vercel AI SDK, Node | ai 7.1.20, @ai-sdk/openai 4.0.144 | Responses | yes | yes | yes | stopped, with an error | stopped, with an error |
| Vercel AI SDK, Node | ai 7.1.20, @ai-sdk/openai 4.0.144 | Chat Completions | yes | yes | yes | stopped, with an error | stopped, with Stoplog's text |

## What each column means

- **Answers arrive:** the client asks a question through Stoplog and gets the model's answer.
- **Tokens counted:** Stoplog's record gained the tokens of that answer.
- **Tool calls recorded:** the client finishes a task that needs one tool call, and the call is in Stoplog's record.
- **A call that is not allowed:** the model asks for a tool that is not on the allowlist, with `FAIL_CLOSED_TYPES=unauthorized_tool`. The tool must not run, and the block must be in the record. The cell says what the client gets.
- **The same with `ON_BLOCK=message`:** the same case with Stoplog set to answer a block with a text the agent can carry on from.

## Three things the checks showed

**With the Responses API a block is always an error.** `ON_BLOCK=message` has no effect there, because the conversation is kept at the provider and Stoplog cannot write an answer into it. This is by design, and the four Responses rows show it. If you want the message, use Chat Completions: the OpenAI Agents SDK and the Vercel AI SDK can both be told to.

**Tokens of a streamed Chat Completions answer are counted only if the client asks the provider for them.** A provider puts token counts into such a stream only when the request says `stream_options: {"include_usage": true}`. Stoplog forwards requests as they are and does not add it.

| Client | What the check does |
| --- | --- |
| OpenAI libraries | passes `stream_options` itself |
| LangGraph | sets `stream_usage=True` on `ChatOpenAI` |
| OpenAI Agents SDK | sets `ModelSettings(include_usage=True)`; without it the streamed answers' tokens were not counted |
| CrewAI, Vercel AI SDK | nothing: they ask on their own |

**What your code has to catch.** When a call is stopped with an error, the client raises one of these:

| Client | Plain answer | Streamed answer |
| --- | --- | --- |
| OpenAI library, Python (also under CrewAI and the OpenAI Agents SDK) | `PermissionDeniedError` | `APIError` |
| OpenAI library, Node | `PermissionDeniedError` | `APIError` |
| Anthropic library, Python | `PermissionDeniedError` | `APIStatusError` |
| Anthropic library, Node | `PermissionDeniedError` | `APIError` |
| LangGraph with `ChatOpenAI` | `OpenAIPermissionDeniedError` | `APIError` |
| LangGraph with `ChatAnthropic` | `AnthropicPermissionDeniedError` | `APIStatusError` |
| Vercel AI SDK | `APICallError` | `APICallError` |

The error's message says what was stopped and why. Its body has `"type": "stoplog_policy_block"` and `"code": "permission_denied"`, so that a client which decides from an error's fields whether to try again does not.

## How the checks work

- **The model is a script** ([compat/model.py](../compat/model.py)). It speaks Chat Completions, Responses and Anthropic Messages, plain and streamed. Asked about an invoice, it asks for the tool `lookup_invoice`. Asked to delete a customer, it asks for `delete_customer`. Otherwise it answers at once.
- **Each client offers both tools** and runs whichever the model asks for.
- **Every client is first run without Stoplog.** If it cannot finish the three tasks against the scripted model alone, its row says so and nothing is claimed about Stoplog.
- **Four Stoplogs are in front of the model,** built from the checkout: for OpenAI's and for Anthropic's API, each with a block as an error and as a message. All four allow `lookup_invoice` only.
- **What Stoplog recorded is read from its console's API** after each case.
- **The network has no way out.** The clients reach the scripted model and the Stoplogs and nothing else, so no check can end up at a real provider.

## What is not checked

- **A real provider.** The scripted model's answers follow the API documentation and all of these clients accept them. A real provider sends more: reasoning items, several tool calls in one answer, refusals, tools it runs itself.
- **Other clients:** the Vercel AI SDK with its Anthropic provider, LangGraph.js, Mastra, AutoGen, Pydantic AI, LlamaIndex, and the Go, Java and .NET libraries.
- **Other APIs:** Gemini, Bedrock, and Azure OpenAI's addresses.
- **More than one agent with two tools:** handoffs between agents, MCP servers, memory, images.
- **Other versions** than the ones in the table.

## Run it yourself

```bash
./compat/run.sh                  # every client
./compat/run.sh langgraph node   # some: libraries, langgraph, crewai, agents, node
```

It needs Docker. Building the images downloads the libraries; the images come to about 2 GB, of which CrewAI's is 800 MB.

To check another version, change it in `compat/python/requirements-*.txt` or `compat/node/package.json` and run again. To add a client, write one function that asks a question with it; [compat/python/check_anthropic.py](../compat/python/check_anthropic.py) is the shortest example.
