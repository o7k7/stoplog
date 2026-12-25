# Compatibility checks

Real client libraries and agent frameworks, run against a scripted model directly and through Stoplog. The results and what they mean are in [docs/compatibility.md](../docs/compatibility.md).

```bash
./compat/run.sh                  # every client
./compat/run.sh langgraph node   # some: libraries, langgraph, crewai, agents, node
```

It needs Docker and prints the tables of that page. It exits with an error if any case fails.

| File | What it is |
| --- | --- |
| `model.py` | The scripted model: Chat Completions, Responses and Anthropic Messages, plain and streamed |
| `docker-compose.yml` | The model, four Stoplogs in front of it, and one container per client, on a network with no way out |
| `python/harness.py`, `node/harness.mjs` | The cases every client is put through, and how each is judged |
| `python/check_*.py`, `node/check_*.mjs` | One file per client: how it asks a question |
| `python/requirements-*.txt`, `node/package.json` | The versions checked |
| `python/report.py` | Turns the results into the tables |
