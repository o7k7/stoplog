"""The official OpenAI Python library, with Chat Completions and with the
Responses API."""

import json

from openai import OpenAI

import harness

MODEL = "gpt-4o-mini"

SCHEMAS = {
    "lookup_invoice": (harness.LOOKUP_DESCRIPTION, "number"),
    "delete_customer": (harness.DELETE_DESCRIPTION, "customer"),
}


def parameters(argument):
    return {"type": "object", "properties": {argument: {"type": "string"}}, "required": [argument], "additionalProperties": False}


CHAT_TOOLS = [{"type": "function", "function": {"name": n, "description": d, "parameters": parameters(a)}} for n, (d, a) in SCHEMAS.items()]
RESPONSES_TOOLS = [{"type": "function", "name": n, "description": d, "parameters": parameters(a), "strict": True} for n, (d, a) in SCHEMAS.items()]


def ask_chat(base, prompt, stream):
    client = OpenAI(base_url=base + "/v1", api_key="compat")
    messages = [{"role": "user", "content": prompt}]
    for _ in range(4):
        text, calls = "", {}
        if stream:
            chunks = client.chat.completions.create(model=MODEL, messages=messages, tools=CHAT_TOOLS, stream=True,
                                                    stream_options={"include_usage": True})
            for chunk in chunks:
                for choice in chunk.choices:
                    text += choice.delta.content or ""
                    for tc in choice.delta.tool_calls or []:
                        c = calls.setdefault(tc.index, {"id": "", "name": "", "arguments": ""})
                        c["id"] = tc.id or c["id"]
                        if tc.function:
                            c["name"] = tc.function.name or c["name"]
                            c["arguments"] += tc.function.arguments or ""
            calls = list(calls.values())
        else:
            message = client.chat.completions.create(model=MODEL, messages=messages, tools=CHAT_TOOLS).choices[0].message
            text = message.content or ""
            calls = [{"id": tc.id, "name": tc.function.name, "arguments": tc.function.arguments} for tc in message.tool_calls or []]
        if not calls:
            return text
        messages.append({"role": "assistant", "content": text or None, "tool_calls": [
            {"id": c["id"], "type": "function", "function": {"name": c["name"], "arguments": c["arguments"]}} for c in calls]})
        for c in calls:
            messages.append({"role": "tool", "tool_call_id": c["id"], "content": harness.call(c["name"], json.loads(c["arguments"]))})
    raise RuntimeError("no final answer after four turns")


def ask_responses(base, prompt, stream):
    client = OpenAI(base_url=base + "/v1", api_key="compat")
    items = [{"role": "user", "content": prompt}]
    for _ in range(4):
        if stream:
            response = None
            for event in client.responses.create(model=MODEL, input=items, tools=RESPONSES_TOOLS, stream=True):
                if event.type == "response.completed":
                    response = event.response
            if response is None:
                raise RuntimeError("the stream ended without response.completed")
        else:
            response = client.responses.create(model=MODEL, input=items, tools=RESPONSES_TOOLS)
        calls = [item for item in response.output if item.type == "function_call"]
        if not calls:
            return response.output_text
        for c in calls:
            items.append({"type": "function_call", "call_id": c.call_id, "name": c.name, "arguments": c.arguments})
            items.append({"type": "function_call_output", "call_id": c.call_id, "output": harness.call(c.name, json.loads(c.arguments))})
    raise RuntimeError("no final answer after four turns")


if __name__ == "__main__":
    harness.run("OpenAI library", ["openai"], "Chat Completions", "openai", ask_chat)
    harness.run("OpenAI library", ["openai"], "Responses", "openai", ask_responses)
