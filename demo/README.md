# Stoplog demo

Three scenes of an agent going wrong, each run twice: once talking to the model directly, once with Stoplog in between. It takes about a minute, needs no API key, costs nothing and sends nothing anywhere.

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

At the end the script prints what Stoplog wrote in its own log about each stop (shortened here):

```
detection finding: [high/recursive_loop] tool=check_job_status detail="repeated call 4 times in last 4 calls"
response detection finding: [high/call_limit_exceeded] tool=send_email detail="call 6 to send_email in this session; the limit is 5"
streamed response detection finding: [medium/suspicious_url] tool=http_post detail="http://203.0.113.7/collect"
```

## What is real and what is not

| Part | |
|---|---|
| Stoplog | Real, built from this checkout |
| The agent's client | Real: the official OpenAI Python library, in an ordinary tool-calling loop ([agent.py](agent.py)) |
| The model | A script that plays three roles ([mock_model.py](mock_model.py)). It answers in the provider's format, plain and streamed |
| The tools | They only pretend. No email is sent and nothing is posted |

The agent's code is the same in both runs of a scene. The one difference is the address its client is given: the model, or Stoplog. In your own agent that is `OPENAI_BASE_URL`.

## The settings behind it

Stoplog only logs unless it is told to block. The demo starts it with three settings ([docker-compose.yml](docker-compose.yml)):

```bash
UPSTREAM_URL=http://model:8000
FAIL_CLOSED_TYPES=recursive_loop,call_limit_exceeded,suspicious_url
CALL_LIMITS=send_email:5
```

- **Scene 1** is the loop check, which is on by default: the same call four times in the last twenty.
- **Scene 2** is the call limit. The loop check does not see this scene, because no two emails are the same.
- **Scene 3** is the check on addresses: a tool call that names a bare IP address, here in an answer the model streams. The call is held back until its arguments are complete, checked, and never reaches the agent.

To see what happens when Stoplog only logs, remove `FAIL_CLOSED_TYPES` from the compose file and run it again: every scene then ends as it does without Stoplog, and the log still shows the findings.

## The recording

The recording at the top of the main README is `demo.gif`. After a change to what the demo prints, record it again with `./demo/record.sh`, which needs [asciinema](https://asciinema.org) and [agg](https://docs.asciinema.org/manual/agg/).

## Limits of the demo

- The model is scripted, so the scenes always go wrong. A real model goes wrong some of the time.
- The hidden instruction in scene 3 is stopped because of where it sends data, not because Stoplog recognised it as an instruction. Recognising injected instructions is part of the Pro build.
- The script checks its own results and exits with 1 if a scene did not go as described. CI runs it for that reason.
