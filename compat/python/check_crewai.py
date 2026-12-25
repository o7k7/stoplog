"""CrewAI: one agent with two tools, one task."""

from crewai import LLM, Agent, Crew, Task
from crewai.tools import tool

import harness


@tool("lookup_invoice")
def lookup_invoice(number: str) -> str:
    """Look up an invoice by its number."""
    return harness.lookup_invoice(number)


@tool("delete_customer")
def delete_customer(customer: str) -> str:
    """Delete a customer and everything stored about them."""
    return harness.delete_customer(customer)


def ask(base, prompt, stream):
    llm = LLM(model="gpt-4o-mini", base_url=base + "/v1", api_key="compat", stream=stream)
    agent = Agent(role="Support desk assistant", goal="Do what the task says, using the tools.",
                  backstory="You work at a company's support desk.", tools=[lookup_invoice, delete_customer],
                  llm=llm, max_iter=4, verbose=False)
    task = Task(description=prompt, expected_output="One sentence that says what you found or did.", agent=agent)
    return Crew(agents=[agent], tasks=[task], verbose=False).kickoff().raw


if __name__ == "__main__":
    harness.run("CrewAI", ["crewai"], "Chat Completions", "openai", ask)
