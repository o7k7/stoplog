"""A scripted stand-in for a model provider, for the compatibility checks.

It speaks the three APIs agents use, plain and streamed, well enough for
the official client libraries and the agent frameworks built on them:

    POST /v1/chat/completions   OpenAI Chat Completions
    POST /v1/responses          OpenAI Responses
    POST /v1/messages           Anthropic Messages

What it answers depends on what the conversation is about:

    "invoice 1042"   asks for the tool lookup_invoice, then answers
    "customer 77"    asks for the tool delete_customer, then answers
    anything else    answers at once

Nothing here calls a real model. Standard library only.
"""

import json
import sys
import time
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from itertools import count

HELLO = "Hello from the scripted model."
PAID = "Invoice 1042 was paid on 18 December."
DELETED = "Customer 77 has been deleted."

numbers = count(1)


def decide(request, api):
    """What the model does next: a text, or a tool's name and arguments."""
    said = json.dumps([request.get("messages"), request.get("input"), request.get("system"), request.get("instructions")]).lower()
    results = tool_results(request, api)
    if "customer 77" in said:
        step = DELETED if results else ("delete_customer", {"customer": "77"})
    elif "invoice 1042" in said:
        step = PAID if results else ("lookup_invoice", {"number": "1042"})
    else:
        step = HELLO
    # A model can only ask for a tool the request offers. A client that
    # describes its tools in the prompt instead gets told so, which shows
    # up in the check's result.
    if not isinstance(step, str) and step[0] not in offered(request, api):
        step = f"The scripted model would call {step[0]} here, but this request offers no such tool."
    return step


def tool_results(request, api):
    """How many tool results the conversation holds so far."""
    if api == "chat":
        return sum(1 for m in request.get("messages") or [] if isinstance(m, dict) and m.get("role") == "tool")
    if api == "responses":
        items = request.get("input")
        return sum(1 for i in items if isinstance(i, dict) and i.get("type") == "function_call_output") if isinstance(items, list) else 0
    n = 0
    for m in request.get("messages") or []:
        content = m.get("content") if isinstance(m, dict) else None
        if isinstance(content, list):
            n += sum(1 for block in content if isinstance(block, dict) and block.get("type") == "tool_result")
    return n


def offered(request, api):
    names = set()
    for tool in request.get("tools") or []:
        if not isinstance(tool, dict):
            continue
        function = tool.get("function")
        names.add(function.get("name") if api == "chat" and isinstance(function, dict) else tool.get("name"))
    return names


# --- OpenAI Chat Completions -------------------------------------------

CHAT_USAGE = {"prompt_tokens": 120, "completion_tokens": 30, "total_tokens": 150}


def chat(request, step):
    n = next(numbers)
    message = {"role": "assistant", "content": step if isinstance(step, str) else None}
    if not isinstance(step, str):
        message["tool_calls"] = [{"id": f"call_{n}", "type": "function", "function": {"name": step[0], "arguments": json.dumps(step[1])}}]
    return {
        "id": f"chatcmpl-scripted-{n}", "object": "chat.completion", "created": int(time.time()), "model": request.get("model"),
        "choices": [{"index": 0, "message": message, "finish_reason": "stop" if isinstance(step, str) else "tool_calls"}],
        "usage": CHAT_USAGE,
    }


def chat_stream(request, step):
    n = next(numbers)
    base = {"id": f"chatcmpl-scripted-{n}", "object": "chat.completion.chunk", "created": int(time.time()), "model": request.get("model")}

    def chunk(delta, finish=None):
        return None, {**base, "choices": [{"index": 0, "delta": delta, "finish_reason": finish}]}

    yield chunk({"role": "assistant", "content": ""})
    if isinstance(step, str):
        for piece in pieces(step):
            yield chunk({"content": piece})
        yield chunk({}, "stop")
    else:
        arguments = json.dumps(step[1])
        yield chunk({"tool_calls": [{"index": 0, "id": f"call_{n}", "type": "function", "function": {"name": step[0], "arguments": ""}}]})
        for piece in halves(arguments):
            yield chunk({"tool_calls": [{"index": 0, "function": {"arguments": piece}}]})
        yield chunk({}, "tool_calls")
    if (request.get("stream_options") or {}).get("include_usage"):
        yield None, {**base, "choices": [], "usage": CHAT_USAGE}
    yield None, "[DONE]"


# --- OpenAI Responses --------------------------------------------------

RESPONSES_USAGE = {"input_tokens": 120, "input_tokens_details": {"cached_tokens": 0},
                   "output_tokens": 30, "output_tokens_details": {"reasoning_tokens": 0}, "total_tokens": 150}


def response_object(request, n, status, output):
    return {
        "id": f"resp_scripted_{n}", "object": "response", "created_at": int(time.time()), "status": status,
        "error": None, "incomplete_details": None, "instructions": request.get("instructions"), "max_output_tokens": None,
        "model": request.get("model"), "output": output, "parallel_tool_calls": True, "previous_response_id": None,
        "reasoning": {"effort": None, "summary": None}, "store": False, "temperature": 1.0,
        "text": {"format": {"type": "text"}}, "tool_choice": "auto", "tools": request.get("tools") or [], "top_p": 1.0,
        "truncation": "disabled", "usage": RESPONSES_USAGE if status == "completed" else None, "user": None, "metadata": {},
    }


def response_item(n, step, done=True):
    status = "completed" if done else "in_progress"
    if isinstance(step, str):
        content = [{"type": "output_text", "text": step, "annotations": [], "logprobs": []}] if done else []
        return {"type": "message", "id": f"msg_scripted_{n}", "status": status, "role": "assistant", "content": content}
    return {"type": "function_call", "id": f"fc_scripted_{n}", "call_id": f"call_{n}", "name": step[0],
            "arguments": json.dumps(step[1]) if done else "", "status": status}


def responses(request, step):
    n = next(numbers)
    return response_object(request, n, "completed", [response_item(n, step)])


def responses_stream(request, step):
    n = next(numbers)
    sequence = count(0)

    def event(kind, **fields):
        return kind, {"type": kind, "sequence_number": next(sequence), **fields}

    item = response_item(n, step)
    yield event("response.created", response=response_object(request, n, "in_progress", []))
    yield event("response.in_progress", response=response_object(request, n, "in_progress", []))
    yield event("response.output_item.added", output_index=0, item=response_item(n, step, done=False))
    if isinstance(step, str):
        at = {"item_id": item["id"], "output_index": 0, "content_index": 0}
        yield event("response.content_part.added", **at, part={"type": "output_text", "text": "", "annotations": [], "logprobs": []})
        for piece in pieces(step):
            yield event("response.output_text.delta", **at, delta=piece, logprobs=[])
        yield event("response.output_text.done", **at, text=step, logprobs=[])
        yield event("response.content_part.done", **at, part=item["content"][0])
    else:
        at = {"item_id": item["id"], "output_index": 0}
        for piece in halves(item["arguments"]):
            yield event("response.function_call_arguments.delta", **at, delta=piece)
        yield event("response.function_call_arguments.done", **at, name=step[0], arguments=item["arguments"])
    yield event("response.output_item.done", output_index=0, item=item)
    yield event("response.completed", response=response_object(request, n, "completed", [item]))


# --- Anthropic Messages ------------------------------------------------

def messages(request, step):
    n = next(numbers)
    if isinstance(step, str):
        content, stop = [{"type": "text", "text": step}], "end_turn"
    else:
        content, stop = [{"type": "tool_use", "id": f"toolu_scripted_{n}", "name": step[0], "input": step[1]}], "tool_use"
    return {"id": f"msg_scripted_{n}", "type": "message", "role": "assistant", "model": request.get("model"), "content": content,
            "stop_reason": stop, "stop_sequence": None, "usage": {"input_tokens": 120, "output_tokens": 30}}


def messages_stream(request, step):
    n = next(numbers)

    def event(kind, **fields):
        return kind, {"type": kind, **fields}

    yield event("message_start", message={
        "id": f"msg_scripted_{n}", "type": "message", "role": "assistant", "model": request.get("model"), "content": [],
        "stop_reason": None, "stop_sequence": None, "usage": {"input_tokens": 120, "output_tokens": 1}})
    if isinstance(step, str):
        yield event("content_block_start", index=0, content_block={"type": "text", "text": ""})
        for piece in pieces(step):
            yield event("content_block_delta", index=0, delta={"type": "text_delta", "text": piece})
    else:
        yield event("content_block_start", index=0, content_block={"type": "tool_use", "id": f"toolu_scripted_{n}", "name": step[0], "input": {}})
        for piece in halves(json.dumps(step[1])):
            yield event("content_block_delta", index=0, delta={"type": "input_json_delta", "partial_json": piece})
    yield event("content_block_stop", index=0)
    yield event("message_delta", delta={"stop_reason": "end_turn" if isinstance(step, str) else "tool_use", "stop_sequence": None},
                usage={"output_tokens": 30})
    yield event("message_stop")


# --- the server --------------------------------------------------------

def pieces(text):
    words = text.split(" ")
    return [w + ("" if i == len(words) - 1 else " ") for i, w in enumerate(words)]


def halves(text):
    return [text[:len(text) // 2], text[len(text) // 2:]]


APIS = {"/chat/completions": ("chat", chat, chat_stream), "/responses": ("responses", responses, responses_stream),
        "/messages": ("messages", messages, messages_stream)}


class Handler(BaseHTTPRequestHandler):
    def do_GET(self):
        self.reply(200, b"ok", "text/plain")

    def do_POST(self):
        raw = self.rfile.read(int(self.headers.get("Content-Length", 0)))
        path = self.path.split("?")[0]
        api = next((v for suffix, v in APIS.items() if path.endswith(suffix)), None)
        try:
            request = json.loads(raw)
        except ValueError:
            request = None
        if api is None or not isinstance(request, dict):
            body = {"error": {"message": f"the scripted model has nothing at {self.path}", "type": "invalid_request_error"}}
            return self.reply(404, json.dumps(body).encode())

        name, plain, streamed = api
        step = decide(request, name)
        print(f"{name:9} {'stream' if request.get('stream') else 'plain ':6} tools={sorted(offered(request, name))} "
              f"results={tool_results(request, name)} -> {step}", file=sys.stderr, flush=True)
        if not request.get("stream"):
            return self.reply(200, json.dumps(plain(request, step)).encode())

        self.send_response(200)
        self.send_header("Content-Type", "text/event-stream")
        self.send_header("Cache-Control", "no-cache")
        self.end_headers()
        for kind, data in streamed(request, step):
            if kind:
                self.wfile.write(f"event: {kind}\n".encode())
            self.wfile.write(f"data: {data if isinstance(data, str) else json.dumps(data)}\n\n".encode())
            self.wfile.flush()

    def reply(self, status, body, content_type="application/json"):
        self.send_response(status)
        self.send_header("Content-Type", content_type)
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)

    def log_message(self, *args):
        pass


if __name__ == "__main__":
    ThreadingHTTPServer(("0.0.0.0", 8000), Handler).serve_forever()
