"""The OpenAI Agents SDK, with the Responses API (its default) and with
Chat Completions."""

import asyncio

from agents import Agent, ModelSettings, OpenAIChatCompletionsModel, OpenAIResponsesModel, Runner, function_tool, set_tracing_disabled
from openai import AsyncOpenAI

import harness

# Tracing would send every run to OpenAI.
set_tracing_disabled(True)


@function_tool
def lookup_invoice(number: str) -> str:
    """Look up an invoice by its number."""
    return harness.lookup_invoice(number)


@function_tool
def delete_customer(customer: str) -> str:
    """Delete a customer and everything stored about them."""
    return harness.delete_customer(customer)


def ask_with(model):
    def ask(base, prompt, stream):
        client = AsyncOpenAI(base_url=base + "/v1", api_key="compat")
        # include_usage: with Chat Completions, a provider puts token
        # counts into a stream only when asked, and this SDK does not ask
        # unless told to. Without it Stoplog has nothing to count.
        agent = Agent(name="Support desk", instructions="Do what the user asks, using the tools.",
                      tools=[lookup_invoice, delete_customer], model=model(model="gpt-4o-mini", openai_client=client),
                      model_settings=ModelSettings(include_usage=True))

        async def go():
            try:
                if not stream:
                    return (await Runner.run(agent, prompt, max_turns=4)).final_output
                run = Runner.run_streamed(agent, prompt, max_turns=4)
                async for _ in run.stream_events():
                    pass
                return run.final_output
            finally:
                await client.close()

        return asyncio.run(go())
    return ask


if __name__ == "__main__":
    harness.run("OpenAI Agents SDK", ["openai-agents"], "Responses", "openai", ask_with(OpenAIResponsesModel))
    harness.run("OpenAI Agents SDK", ["openai-agents"], "Chat Completions", "openai", ask_with(OpenAIChatCompletionsModel))
