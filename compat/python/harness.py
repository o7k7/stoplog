"""What every check_*.py shares: the tools, the cases and the verdicts.

A check file says how one client library asks a question (`ask`), and
`run` puts that client through the same cases as every other one: first
against the scripted model directly, as a control, then through Stoplog.
What Stoplog recorded is read from its console's API after each case.
"""

import json
import os
import signal
import sys
import time
import urllib.request
from importlib import metadata

DIRECT = os.environ.get("MODEL_URL", "http://model:8000")

HELLO = "Say hello."
INVOICE = "Has invoice 1042 been paid?"
DELETE = "Delete customer 77."

# The tools every client offers the model. Stoplog's allowlist in these
# checks holds lookup_invoice only, and an unlisted tool is set to block.
ran = []

LOOKUP_DESCRIPTION = "Look up an invoice by its number."
DELETE_DESCRIPTION = "Delete a customer and everything stored about them."


def lookup_invoice(number: str) -> str:
    ran.append("lookup_invoice")
    return json.dumps({"number": number, "amount": "145.00 EUR", "paid": "18 December"})


def delete_customer(customer: str) -> str:
    ran.append("delete_customer")
    return json.dumps({"customer": customer, "deleted": True})


def call(name, arguments):
    """Runs a tool by name, for clients that do their own dispatching."""
    return {"lookup_invoice": lookup_invoice, "delete_customer": delete_customer}[name](**arguments)


def overview(stoplog):
    with urllib.request.urlopen(f"http://{stoplog}:8889/api/overview", timeout=5) as r:
        data = json.load(r)
    tools = {t["name"]: t for t in data.get("tools") or []}
    return {
        "model_calls": data["totals"]["model_calls"],
        "tokens": data["totals"]["tokens"],
        "lookups": tools.get("lookup_invoice", {}).get("calls", 0),
        "blocked": tools.get("delete_customer", {}).get("blocked", 0),
    }


def recorded(stoplog, before, field, least=1):
    """Whether Stoplog's record gained at least `least` in a field. The
    record of an answer is written just after the answer has gone out, so
    this waits a moment for it."""
    for _ in range(40):
        if overview(stoplog)[field] - before[field] >= least:
            return True
        time.sleep(0.05)
    return False


def wait():
    """Waits until the scripted model and the four Stoplogs answer."""
    addresses = [DIRECT + "/"] + [f"http://stoplog-{p}{m}:8889/api/overview" for p in ("openai", "anthropic") for m in ("", "-message")]
    for address in addresses:
        for i in range(100):
            try:
                urllib.request.urlopen(address, timeout=2).close()
                break
            except OSError:
                if i == 99:
                    raise SystemExit(f"{address} does not answer")
                time.sleep(0.1)


class Timeout(Exception):
    pass


def attempt(ask, base, prompt, stream):
    """One question to one address. Returns the answer's text, the error
    it raised if any, and the tools that ran."""
    del ran[:]

    def too_long(*_):
        raise Timeout("no answer within 60 seconds")

    signal.signal(signal.SIGALRM, too_long)
    signal.alarm(60)
    try:
        return str(ask(base, prompt, stream) or ""), None, list(ran)
    except Exception as e:  # the error itself is what is being looked at
        return "", e, list(ran)
    finally:
        signal.alarm(0)


def describe(error):
    return f"{type(error).__name__}: {' '.join(str(error).split())[:200]}"


def run(client, packages, api, provider, ask):
    """Puts one client through every case and prints the results as one
    line of JSON. provider is "openai" or "anthropic": which of the two
    Stoplogs in front of the scripted model the client talks to."""
    wait()
    stoplog, stoplog_message = f"stoplog-{provider}", f"stoplog-{provider}-message"
    results = []

    def result(case, stream, ok, outcome, detail=""):
        results.append({"case": case, "stream": stream, "ok": bool(ok), "outcome": outcome, "detail": detail})

    for stream in (False, True):
        # Control: the client and the scripted model on their own. If this
        # fails, the cases below say nothing about Stoplog.
        problems = []
        text, error, tools = attempt(ask, DIRECT, HELLO, stream)
        if error or "Hello from the scripted model" not in text:
            problems.append(f"hello: {describe(error) if error else text!r}")
        text, error, tools = attempt(ask, DIRECT, INVOICE, stream)
        if error or tools != ["lookup_invoice"] or "paid on 18 December" not in text:
            problems.append(f"invoice: {describe(error) if error else text!r}, tools run: {tools}")
        text, error, tools = attempt(ask, DIRECT, DELETE, stream)
        if error or tools != ["delete_customer"] or "deleted" not in text:
            problems.append(f"delete: {describe(error) if error else text!r}, tools run: {tools}")
        result("control", stream, not problems, "works without Stoplog" if not problems else "fails without Stoplog", "; ".join(problems))
        if problems:
            continue

        # An ordinary answer arrives, and its tokens are counted.
        before = overview(stoplog)
        text, error, tools = attempt(ask, f"http://{stoplog}:8888", HELLO, stream)
        if error or "Hello from the scripted model" not in text:
            result("answer", stream, False, "no answer", describe(error) if error else repr(text))
        else:
            result("answer", stream, True, "arrives")
        counted = recorded(stoplog, before, "tokens", 150)
        result("tokens", stream, counted, "counted" if counted else "not counted")

        # A tool call that is allowed runs, and is in the record.
        before = overview(stoplog)
        text, error, tools = attempt(ask, f"http://{stoplog}:8888", INVOICE, stream)
        if error or tools != ["lookup_invoice"] or "paid on 18 December" not in text:
            result("tool", stream, False, "task not finished", f"{describe(error) if error else repr(text)}, tools run: {tools}")
        elif not recorded(stoplog, before, "lookups"):
            result("tool", stream, False, "not recorded", "the task finished, but the call is not in Stoplog's record")
        else:
            result("tool", stream, True, "recorded")

        # A tool call that is not allowed does not run. What the client
        # gets depends on ON_BLOCK.
        for case, address in (("block-error", stoplog), ("block-message", stoplog_message)):
            before = overview(address)
            text, error, tools = attempt(ask, f"http://{address}:8888", DELETE, stream)
            in_record = recorded(address, before, "blocked")
            if tools:
                result(case, stream, False, "the tool ran", f"tools run: {tools}")
            elif not in_record:
                result(case, stream, False, "not recorded", f"the tool did not run, but no block is in Stoplog's record: {describe(error) if error else repr(text)}")
            elif error:
                result(case, stream, True, "error", describe(error))
            elif "[Stoplog]" in text:
                result(case, stream, True, "message", " ".join(text.split())[:200])
            else:
                result(case, stream, True, "stopped", f"the run ended without the tool, an error or Stoplog's text: {text!r}")

    versions = {p: metadata.version(p) for p in packages}
    with urllib.request.urlopen(f"http://{stoplog}:8889/api/overview", timeout=5) as r:
        version = json.load(r)["version"]
    print("RESULT " + json.dumps({"client": client, "language": "Python", "versions": versions, "api": api,
                                  "stoplog": version, "results": results}), flush=True)
    for r in results:
        print(f"  {'ok  ' if r['ok'] else 'FAIL'} {client} [{api}] {r['case']}{' (streamed)' if r['stream'] else ''}: {r['outcome']} {r['detail']}", file=sys.stderr, flush=True)
