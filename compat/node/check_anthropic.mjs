// The official Anthropic Node library.

import Anthropic from '@anthropic-ai/sdk';
import { DELETE_DESCRIPTION, LOOKUP_DESCRIPTION, call, run } from './harness.mjs';

const MODEL = 'claude-sonnet-4-5';
const TOOLS = [
  { name: 'lookup_invoice', description: LOOKUP_DESCRIPTION, input_schema: { type: 'object', properties: { number: { type: 'string' } }, required: ['number'] } },
  { name: 'delete_customer', description: DELETE_DESCRIPTION, input_schema: { type: 'object', properties: { customer: { type: 'string' } }, required: ['customer'] } },
];

async function ask(base, prompt, stream) {
  const client = new Anthropic({ baseURL: base, apiKey: 'compat' });
  const messages = [{ role: 'user', content: prompt }];
  for (let turn = 0; turn < 4; turn++) {
    const request = { model: MODEL, max_tokens: 1024, messages, tools: TOOLS };
    const message = stream ? await client.messages.stream(request).finalMessage() : await client.messages.create(request);
    const calls = message.content.filter((block) => block.type === 'tool_use');
    if (!calls.length) return message.content.filter((block) => block.type === 'text').map((block) => block.text).join('');
    messages.push({ role: 'assistant', content: message.content });
    messages.push({ role: 'user', content: calls.map((c) => ({ type: 'tool_result', tool_use_id: c.id, content: call(c.name, c.input) })) });
  }
  throw new Error('no final answer after four turns');
}

await run('Anthropic library', ['@anthropic-ai/sdk'], 'Messages', 'anthropic', ask);
