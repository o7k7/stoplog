// What every check_*.mjs shares: the tools, the cases and the verdicts.
// The same cases as python/harness.py, which says more about them.

import { readFileSync } from 'node:fs';
import { createRequire } from 'node:module';

const DIRECT = process.env.MODEL_URL ?? 'http://model:8000';

const HELLO = 'Say hello.';
const INVOICE = 'Has invoice 1042 been paid?';
const DELETE = 'Delete customer 77.';

export const LOOKUP_DESCRIPTION = 'Look up an invoice by its number.';
export const DELETE_DESCRIPTION = 'Delete a customer and everything stored about them.';

const ran = [];

export function lookupInvoice({ number }) {
  ran.push('lookup_invoice');
  return JSON.stringify({ number, amount: '145.00 EUR', paid: '18 December' });
}

export function deleteCustomer({ customer }) {
  ran.push('delete_customer');
  return JSON.stringify({ customer, deleted: true });
}

// Runs a tool by name, for clients that do their own dispatching.
export function call(name, args) {
  return { lookup_invoice: lookupInvoice, delete_customer: deleteCustomer }[name](args);
}

const sleep = (ms) => new Promise((resolve) => setTimeout(resolve, ms));

async function overview(stoplog) {
  const data = await (await fetch(`http://${stoplog}:8889/api/overview`)).json();
  const tools = Object.fromEntries((data.tools ?? []).map((t) => [t.name, t]));
  return {
    version: data.version,
    tokens: data.totals.tokens,
    lookups: tools.lookup_invoice?.calls ?? 0,
    blocked: tools.delete_customer?.blocked ?? 0,
  };
}

async function recorded(stoplog, before, field, least = 1) {
  for (let i = 0; i < 40; i++) {
    if ((await overview(stoplog))[field] - before[field] >= least) return true;
    await sleep(50);
  }
  return false;
}

async function wait() {
  const addresses = [`${DIRECT}/`];
  for (const p of ['openai', 'anthropic']) for (const m of ['', '-message']) addresses.push(`http://stoplog-${p}${m}:8889/api/overview`);
  for (const address of addresses) {
    for (let i = 0; ; i++) {
      try {
        await fetch(address);
        break;
      } catch (e) {
        if (i === 99) throw new Error(`${address} does not answer`);
        await sleep(100);
      }
    }
  }
}

// One question to one address: the answer's text, the error it raised if
// any, and the tools that ran.
async function attempt(ask, base, prompt, stream) {
  ran.length = 0;
  let timer;
  const tooLong = new Promise((_, reject) => {
    timer = setTimeout(() => reject(new Error('no answer within 60 seconds')), 60_000);
  });
  try {
    const text = await Promise.race([ask(base, prompt, stream), tooLong]);
    return { text: String(text ?? ''), error: null, tools: [...ran] };
  } catch (error) {
    return { text: '', error, tools: [...ran] };
  } finally {
    clearTimeout(timer);
  }
}

const describe = (error) => `${error?.constructor?.name ?? 'Error'}: ${String(error?.message ?? error).split(/\s+/).join(' ').slice(0, 200)}`;

function installed(name) {
  const require = createRequire(import.meta.url);
  let dir = require.resolve(name);
  for (let i = 0; i < 6; i++) {
    dir = dir.slice(0, dir.lastIndexOf('/'));
    try {
      const pkg = JSON.parse(readFileSync(`${dir}/package.json`, 'utf8'));
      if (pkg.name === name) return pkg.version;
    } catch {}
  }
  return 'unknown';
}

export async function run(client, packages, api, provider, ask) {
  await wait();
  const stoplog = `stoplog-${provider}`;
  const results = [];
  const result = (c, stream, ok, outcome, detail = '') => results.push({ case: c, stream, ok: Boolean(ok), outcome, detail });
  const same = (a, b) => a.length === b.length && a.every((v, i) => v === b[i]);

  for (const stream of [false, true]) {
    const problems = [];
    let r = await attempt(ask, DIRECT, HELLO, stream);
    if (r.error || !r.text.includes('Hello from the scripted model')) problems.push(`hello: ${r.error ? describe(r.error) : JSON.stringify(r.text)}`);
    r = await attempt(ask, DIRECT, INVOICE, stream);
    if (r.error || !same(r.tools, ['lookup_invoice']) || !r.text.includes('paid on 18 December')) problems.push(`invoice: ${r.error ? describe(r.error) : JSON.stringify(r.text)}, tools run: ${r.tools}`);
    r = await attempt(ask, DIRECT, DELETE, stream);
    if (r.error || !same(r.tools, ['delete_customer']) || !r.text.includes('deleted')) problems.push(`delete: ${r.error ? describe(r.error) : JSON.stringify(r.text)}, tools run: ${r.tools}`);
    result('control', stream, problems.length === 0, problems.length ? 'fails without Stoplog' : 'works without Stoplog', problems.join('; '));
    if (problems.length) continue;

    let before = await overview(stoplog);
    r = await attempt(ask, `http://${stoplog}:8888`, HELLO, stream);
    if (r.error || !r.text.includes('Hello from the scripted model')) result('answer', stream, false, 'no answer', r.error ? describe(r.error) : JSON.stringify(r.text));
    else result('answer', stream, true, 'arrives');
    const counted = await recorded(stoplog, before, 'tokens', 150);
    result('tokens', stream, counted, counted ? 'counted' : 'not counted');

    before = await overview(stoplog);
    r = await attempt(ask, `http://${stoplog}:8888`, INVOICE, stream);
    if (r.error || !same(r.tools, ['lookup_invoice']) || !r.text.includes('paid on 18 December')) result('tool', stream, false, 'task not finished', `${r.error ? describe(r.error) : JSON.stringify(r.text)}, tools run: ${r.tools}`);
    else if (!(await recorded(stoplog, before, 'lookups'))) result('tool', stream, false, 'not recorded', "the task finished, but the call is not in Stoplog's record");
    else result('tool', stream, true, 'recorded');

    for (const [c, address] of [['block-error', stoplog], ['block-message', `${stoplog}-message`]]) {
      before = await overview(address);
      r = await attempt(ask, `http://${address}:8888`, DELETE, stream);
      const inRecord = await recorded(address, before, 'blocked');
      if (r.tools.length) result(c, stream, false, 'the tool ran', `tools run: ${r.tools}`);
      else if (!inRecord) result(c, stream, false, 'not recorded', `the tool did not run, but no block is in Stoplog's record: ${r.error ? describe(r.error) : JSON.stringify(r.text)}`);
      else if (r.error) result(c, stream, true, 'error', describe(r.error));
      else if (r.text.includes('[Stoplog]')) result(c, stream, true, 'message', r.text.split(/\s+/).join(' ').slice(0, 200));
      else result(c, stream, true, 'stopped', `the run ended without the tool, an error or Stoplog's text: ${JSON.stringify(r.text)}`);
    }
  }

  const versions = Object.fromEntries(packages.map((p) => [p, installed(p)]));
  const version = (await overview(stoplog)).version;
  console.log('RESULT ' + JSON.stringify({ client, language: 'Node', versions, api, stoplog: version, results }));
  for (const r of results) console.error(`  ${r.ok ? 'ok  ' : 'FAIL'} ${client} [${api}] ${r.case}${r.stream ? ' (streamed)' : ''}: ${r.outcome} ${r.detail}`);
}
