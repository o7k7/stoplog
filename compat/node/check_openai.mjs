// The official OpenAI Node library, with Chat Completions and with the
// Responses API.

import OpenAI from 'openai';
import { DELETE_DESCRIPTION, LOOKUP_DESCRIPTION, call, run } from './harness.mjs';

const MODEL = 'gpt-4o-mini';
const SCHEMAS = { lookup_invoice: [LOOKUP_DESCRIPTION, 'number'], delete_customer: [DELETE_DESCRIPTION, 'customer'] };
const parameters = (argument) => ({ type: 'object', properties: { [argument]: { type: 'string' } }, required: [argument], additionalProperties: false });
const CHAT_TOOLS = Object.entries(SCHEMAS).map(([name, [description, a]]) => ({ type: 'function', function: { name, description, parameters: parameters(a) } }));
const RESPONSES_TOOLS = Object.entries(SCHEMAS).map(([name, [description, a]]) => ({ type: 'function', name, description, parameters: parameters(a), strict: true }));

async function askChat(base, prompt, stream) {
  const client = new OpenAI({ baseURL: `${base}/v1`, apiKey: 'compat' });
  const messages = [{ role: 'user', content: prompt }];
  for (let turn = 0; turn < 4; turn++) {
    let text = '';
    let calls = [];
    if (stream) {
      const byIndex = {};
      const chunks = await client.chat.completions.create({ model: MODEL, messages, tools: CHAT_TOOLS, stream: true, stream_options: { include_usage: true } });
      for await (const chunk of chunks) {
        for (const choice of chunk.choices) {
          text += choice.delta.content ?? '';
          for (const tc of choice.delta.tool_calls ?? []) {
            const c = (byIndex[tc.index] ??= { id: '', name: '', arguments: '' });
            c.id = tc.id ?? c.id;
            c.name = tc.function?.name ?? c.name;
            c.arguments += tc.function?.arguments ?? '';
          }
        }
      }
      calls = Object.values(byIndex);
    } else {
      const message = (await client.chat.completions.create({ model: MODEL, messages, tools: CHAT_TOOLS })).choices[0].message;
      text = message.content ?? '';
      calls = (message.tool_calls ?? []).map((tc) => ({ id: tc.id, name: tc.function.name, arguments: tc.function.arguments }));
    }
    if (!calls.length) return text;
    messages.push({ role: 'assistant', content: text || null, tool_calls: calls.map((c) => ({ id: c.id, type: 'function', function: { name: c.name, arguments: c.arguments } })) });
    for (const c of calls) messages.push({ role: 'tool', tool_call_id: c.id, content: call(c.name, JSON.parse(c.arguments)) });
  }
  throw new Error('no final answer after four turns');
}

async function askResponses(base, prompt, stream) {
  const client = new OpenAI({ baseURL: `${base}/v1`, apiKey: 'compat' });
  const items = [{ role: 'user', content: prompt }];
  for (let turn = 0; turn < 4; turn++) {
    let response;
    if (stream) {
      for await (const event of await client.responses.create({ model: MODEL, input: items, tools: RESPONSES_TOOLS, stream: true })) {
        if (event.type === 'response.completed') response = event.response;
      }
      if (!response) throw new Error('the stream ended without response.completed');
    } else {
      response = await client.responses.create({ model: MODEL, input: items, tools: RESPONSES_TOOLS });
    }
    const calls = response.output.filter((item) => item.type === 'function_call');
    if (!calls.length) {
      return response.output.flatMap((item) => (item.type === 'message' ? item.content : [])).map((part) => part.text ?? '').join('');
    }
    for (const c of calls) {
      items.push({ type: 'function_call', call_id: c.call_id, name: c.name, arguments: c.arguments });
      items.push({ type: 'function_call_output', call_id: c.call_id, output: call(c.name, JSON.parse(c.arguments)) });
    }
  }
  throw new Error('no final answer after four turns');
}

await run('OpenAI library', ['openai'], 'Chat Completions', 'openai', askChat);
await run('OpenAI library', ['openai'], 'Responses', 'openai', askResponses);
