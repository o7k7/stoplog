// The Vercel AI SDK with its OpenAI provider, with the Responses API (the
// provider's default) and with Chat Completions.

import { createOpenAI } from '@ai-sdk/openai';
import { generateText, jsonSchema, stepCountIs, streamText, tool } from 'ai';
import { DELETE_DESCRIPTION, LOOKUP_DESCRIPTION, deleteCustomer, lookupInvoice, run } from './harness.mjs';

const schema = (argument) => jsonSchema({ type: 'object', properties: { [argument]: { type: 'string' } }, required: [argument], additionalProperties: false });
const tools = {
  lookup_invoice: tool({ description: LOOKUP_DESCRIPTION, inputSchema: schema('number'), execute: async (input) => lookupInvoice(input) }),
  delete_customer: tool({ description: DELETE_DESCRIPTION, inputSchema: schema('customer'), execute: async (input) => deleteCustomer(input) }),
};

const askWith = (pick) => async (base, prompt, stream) => {
  const model = pick(createOpenAI({ baseURL: `${base}/v1`, apiKey: 'compat' }));
  if (!stream) return (await generateText({ model, prompt, tools, stopWhen: stepCountIs(4) })).text;
  const result = streamText({ model, prompt, tools, stopWhen: stepCountIs(4), onError: () => {} });
  for await (const part of result.fullStream) {
    if (part.type === 'error') throw part.error;
  }
  return await result.text;
};

await run('Vercel AI SDK', ['ai', '@ai-sdk/openai'], 'Responses', 'openai', askWith((openai) => openai.responses('gpt-4o-mini')));
await run('Vercel AI SDK', ['ai', '@ai-sdk/openai'], 'Chat Completions', 'openai', askWith((openai) => openai.chat('gpt-4o-mini')));
