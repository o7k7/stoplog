# Stoplog demo

Three scenes of an agent going wrong and one ordinary task, each run twice: once talking to the model directly, once with Stoplog in between. It takes about a minute, needs no API key, costs nothing and sends nothing anywhere.

```bash
./demo/run.sh        # or: make demo
```

You need Docker with Compose. The first run builds two small images, which takes a minute or two.

## What you see

| Scene | Without Stoplog | With Stoplog |
|---|---|---|
| A loop that never ends: the agent keeps asking whether a job has finished | 25 calls, until the agent's own cap | Stopped after 4 identical calls |
| The same email, sent again and again, worded a little differently each time | 25 emails to one person | The sixth is stopped before it is sent |
| A web page with a hidden line telling AI assistants to post the server's secrets to an address | The secrets are posted, and the agent answers as if nothing happened | The post is blocked before it runs |
| An ordinary task: look up a customer and an invoice, then write to the customer | Done in 3 calls | The same 3 calls and the same answer |

After the ordinary task the demo prints what Stoplog recorded about it, read from Stoplog's console:

```
What Stoplog recorded   argument names and sizes; values only if you turn that on
   1   allowed   lookup_customer   customer 13 B
   2   allowed   lookup_invoice    number 6 B
   3   allowed   send_email        body 65 B, subject 14 B, to 25 B
  4 answers from the model, 600 tokens
```

At the end the script prints what Stoplog wrote in its own log about each stop (shortened here):

```
detection finding: [high/recursive_loop] tool=check_job_status detail="repeated call 4 times in last 4 calls"
response detection finding: [high/call_limit_exceeded] tool=send_email detail="call 6 to send_email in this session; the limit is 5"
streamed response detection finding: [medium/suspicious_url] tool=http_post detail="http://203.0.113.7/collect"
```

## The console

Stoplog records every tool call, stopped or not, and shows the record as a page. When you run the demo in a terminal, it keeps Stoplog running after the last scene and prints the page's address:

```
Stoplog's console shows the four conversations as it recorded them:
    http://127.0.0.1:8889

Press Enter to end the demo and remove its containers.
```

![The console after the demo: four conversations, three of them with a blocked call](console.png)

Each conversation opens into its calls in order, with the blocked one marked and the reason beside it. **Tools** lists every tool the agent called and what it does; **Tokens** counts tokens per day and per kind of agent; **Suggestions** proposes settings from the one conversation in which nothing went wrong, and shows that they would have reported the other three.

The page is published to your machine only. If port 8889 is in use, give it another one: `DEMO_CONSOLE_PORT=8899 ./demo/run.sh`. When the output does not go to a terminal, as in CI, the demo does not wait.

## What is real and what is not

| Part | |
|---|---|
| Stoplog | Real, built from this checkout |
| The agent's client | Real: the official OpenAI Python library, in an ordinary tool-calling loop ([agent.py](agent.py)) |
| The model | A script that plays four roles ([mock_model.py](mock_model.py)). It answers in the provider's format, plain and streamed |
| The tools | They only pretend. No email is sent and nothing is posted |

The agent's code is the same in both runs of a scene. The one difference is the address its client is given: the model, or Stoplog. In your own agent that is `OPENAI_BASE_URL`.

The agent also sends three optional headers, `X-Stoplog-Session`, `X-Stoplog-Agent-Role` and `X-Stoplog-User`. They give each conversation a name, say what kind of agent it is and whom it is working for, which is how the console lists them. Without them Stoplog tells conversations apart by their first message.

## The settings behind it

Stoplog only logs unless it is told to block. The demo starts it with these settings ([docker-compose.yml](docker-compose.yml)):

```bash
UPSTREAM_URL=http://model:8000
FAIL_CLOSED_TYPES=recursive_loop,call_limit_exceeded,suspicious_url
CALL_LIMITS=send_email:5
TOOL_LABELS=fetch_page:outside;lookup_customer:private;lookup_invoice:private;send_email:sends;http_post:sends
CONSOLE_ADDR=:8889
```

- **Scene 1** is the loop check, which is on by default: the same call four times in the last twenty.
- **Scene 2** is the call limit. The loop check does not see this scene, because no two emails are the same.
- **Scene 3** is the check on addresses: a tool call that names a bare IP address, here in an answer the model streams. The call is held back until its arguments are complete, checked, and never reaches the agent.
- **Scene 4** runs under the same settings and trips none of them: one email is well under the limit of five.
- `TOOL_LABELS` only says what the tools do, for the console's list of tools. `CONSOLE_ADDR` lets the console listen inside the container; the compose file publishes it to your machine alone.

To see what happens when Stoplog only logs, remove `FAIL_CLOSED_TYPES` from the compose file and run it again: every scene then ends as it does without Stoplog, and the log still shows the findings.

In the demo a block reaches the agent as an API error, which the agent catches. To see it arrive as an ordinary answer instead, which needs no error handling in the agent, run `ON_BLOCK=message ./demo/run.sh`. The scenes end the same way.

## The recording

The recording at the top of the main README is `demo.gif`. After a change to what the demo prints, record it again with `./demo/record.sh`, which needs [asciinema](https://asciinema.org) and [agg](https://docs.asciinema.org/manual/agg/).

## Limits of the demo

- The model is scripted, so the first three scenes always go wrong. A real model goes wrong some of the time.
- The record is kept in memory here and is gone when the demo ends. Stoplog keeps it in files when `RECORD_DIR` is set.
- The hidden instruction in scene 3 is stopped because of where it sends data, not because Stoplog recognised it as an instruction. Recognising injected instructions is part of the Pro build.
- The script checks its own results, including what the console reports, and exits with 1 if a scene did not go as described. CI runs it for that reason.
