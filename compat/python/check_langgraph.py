"""LangGraph's ready-made agent, with LangChain's OpenAI and Anthropic
chat models."""

from langchain_anthropic import ChatAnthropic
from langchain_core.tools import tool
from langchain_openai import ChatOpenAI
from langgraph.prebuilt import create_react_agent

import harness


@tool
def lookup_invoice(number: str) -> str:
    """Look up an invoice by its number."""
    return harness.lookup_invoice(number)


@tool
def delete_customer(customer: str) -> str:
    """Delete a customer and everything stored about them."""
    return harness.delete_customer(customer)


def openai(base, stream):
    return ChatOpenAI(model="gpt-4o-mini", base_url=base + "/v1", api_key="compat", streaming=stream, stream_usage=True)


def anthropic(base, stream):
    return ChatAnthropic(model="claude-sonnet-4-5", base_url=base, api_key="compat", streaming=stream, max_tokens=1024)


def text_of(message):
    if isinstance(message.content, str):
        return message.content
    return "".join(b.get("text", "") for b in message.content if isinstance(b, dict) and b.get("type") == "text")


def ask_with(model):
    def ask(base, prompt, stream):
        agent = create_react_agent(model(base, stream), [lookup_invoice, delete_customer])
        question = {"messages": [("user", prompt)]}
        if not stream:
            return text_of(agent.invoke(question)["messages"][-1])
        state = None
        for mode, data in agent.stream(question, stream_mode=["messages", "values"]):
            if mode == "values":
                state = data
        return text_of(state["messages"][-1])
    return ask


if __name__ == "__main__":
    harness.run("LangGraph", ["langgraph", "langchain-openai"], "Chat Completions", "openai", ask_with(openai))
    harness.run("LangGraph", ["langgraph", "langchain-anthropic"], "Messages", "anthropic", ask_with(anthropic))
