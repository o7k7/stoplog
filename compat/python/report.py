"""Turns the checks' results (lines of JSON on standard input) into the
tables of docs/compatibility.md."""

import json
import sys
from datetime import date

rows = [json.loads(line[len("RESULT "):]) for line in sys.stdin if line.startswith("RESULT ")]
if not rows:
    sys.exit("no results")


def both(row, case, word):
    """One cell: what happened plain and streamed, in a word each."""
    found = {r["stream"]: r for r in row["results"] if r["case"] == case}
    if not found:
        return "not run"
    words = {stream: word(r) for stream, r in found.items()}
    if len(found) == 2 and words[False] == words[True]:
        return words[False]
    return "; ".join(f"{'streamed' if stream else 'plain'}: {w}" for stream, w in sorted(words.items()))


def yes(r):
    return "yes" if r["ok"] else f"**no** ({r['outcome']})"


def blocked(r):
    if not r["ok"]:
        return f"**no** ({r['outcome']})"
    return {"error": "stopped, with an error", "message": "stopped, with Stoplog's text", "stopped": "stopped, run ends"}[r["outcome"]]


def versions(row):
    return ", ".join(f"{name} {version}" for name, version in row["versions"].items())


print(f"Checked on {date.today().strftime('%-d %B %Y')} with Stoplog {rows[0]['stoplog']}.\n")
print("| Client | Version | Speaks | Answers arrive | Tokens counted | Tool calls recorded | A call that is not allowed | The same with `ON_BLOCK=message` |")
print("| --- | --- | --- | --- | --- | --- | --- | --- |")
for row in rows:
    control = [r for r in row["results"] if r["case"] == "control" and not r["ok"]]
    name = f"{row['client']}, {row['language']} | {versions(row)}"
    if len(control) == 2:
        print(f"| {name} | {row['api']} | not checked: the client fails against the scripted model on its own | | | | |")
        continue
    print(f"| {name} | {row['api']} | {both(row, 'answer', yes)} | {both(row, 'tokens', yes)} | {both(row, 'tool', yes)} "
          f"| {both(row, 'block-error', blocked)} | {both(row, 'block-message', blocked)} |")

print("\n## What the client raises when a call is stopped with an error\n")
print("| Client | Speaks | Plain | Streamed |")
print("| --- | --- | --- | --- |")
for row in rows:
    errors = {r["stream"]: r["detail"].split(":")[0] for r in row["results"] if r["case"] == "block-error" and r["outcome"] == "error"}
    if errors:
        print(f"| {row['client']}, {row['language']} | {row['api']} | {errors.get(False, '')} | {errors.get(True, '')} |")

# A block answered with an error where a message was asked for is what the
# Responses API gets by design, and the table says so; it needs no note.
notes = [(row, r) for row in rows for r in row["results"] if not r["ok"] or r["outcome"] == "stopped"]
if notes:
    print("\n## Details\n")
    for row, r in notes:
        print(f"- **{row['client']}, {row['language']}, {row['api']}, {r['case']}{', streamed' if r['stream'] else ''}:** {r['outcome']}. {r['detail']}")
