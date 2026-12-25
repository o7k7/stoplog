"""The official Anthropic Python library."""

from anthropic import Anthropic

import harness

MODEL = "claude-sonnet-4-5"

TOOLS = [
    {"name": "lookup_invoice", "description": harness.LOOKUP_DESCRIPTION,
     "input_schema": {"type": "object", "properties": {"number": {"type": "string"}}, "required": ["number"]}},
    {"name": "delete_customer", "description": harness.DELETE_DESCRIPTION,
     "input_schema": {"type": "object", "properties": {"customer": {"type": "string"}}, "required": ["customer"]}},
]


def ask(base, prompt, stream):
    client = Anthropic(base_url=base, api_key="compat")
    messages = [{"role": "user", "content": prompt}]
    for _ in range(4):
        if stream:
            with client.messages.stream(model=MODEL, max_tokens=1024, messages=messages, tools=TOOLS) as s:
                for _ in s.text_stream:
                    pass
                message = s.get_final_message()
        else:
            message = client.messages.create(model=MODEL, max_tokens=1024, messages=messages, tools=TOOLS)
        calls = [block for block in message.content if block.type == "tool_use"]
        if not calls:
            return "".join(block.text for block in message.content if block.type == "text")
        messages.append({"role": "assistant", "content": message.content})
        messages.append({"role": "user", "content": [
            {"type": "tool_result", "tool_use_id": c.id, "content": harness.call(c.name, c.input)} for c in calls]})
    raise RuntimeError("no final answer after four turns")


if __name__ == "__main__":
    harness.run("Anthropic library", ["anthropic"], "Messages", "anthropic", ask)
