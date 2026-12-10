import fs from 'node:fs';
import { test, expect, type Browser, type BrowserContext } from '@playwright/test';
import { ctl, env, session, sql, T, type Api } from './support';
import { geminiScript } from './support';

// CP.06 measurement: how many database connections ONE Copilot call (ask with a CRM tool, confirm of a CRM write) holds while the CRM is slow, and what that does to an unrelated
// request when the api pool is small. Runs only with COPILOT_CAPACITY=1 against a stack whose api was restarted with `pool_max_conns=<N>` in its database URL (see
// docs/product/COPILOT-HOMOLOGATION.md, "Capacidade"). Needs the state file CJ00 left (conversation, company, ticket). Simulated CRM, throwaway PostgreSQL: it measures the
// connection accounting of OUR code, not the timing of a real CRM.
test.skip(!process.env.COPILOT_CAPACITY, 'capacity measurement: set COPILOT_CAPACITY=1');

const A = T(env.ta);
const STATE = `${process.env.E2E_OUT ?? '/tmp'}/copilot-state.json`;
const st = (process.env.COPILOT_CAPACITY ? JSON.parse(fs.readFileSync(STATE, 'utf8')) : {}) as { conv: string; company: string; ticket: string };
const DELAY = Number(process.env.COPILOT_CRM_DELAY_MS ?? 6000);
const ctxs: BrowserContext[] = [];
const open = async (browser: Browser, who: Parameters<typeof session>[1]) => { const x = await session(browser, who); ctxs.push(x.ctx); return x; };
test.afterAll(async () => { for (const c of ctxs) await c.close().catch(() => {}); });

const timed = async (fn: () => Promise<{ status: number }>) => { const t0 = Date.now(); const r = await fn().catch(() => ({ status: -1 })); return { ms: Date.now() - t0, status: r.status }; };
const conns = () => {
  const q = (where: string) => Number(sql(`SELECT count(*) FROM pg_stat_activity WHERE datname=current_database() AND usename='omnira_app' AND ${where}`));
  return { total: q('true'), idleInTx: q("state='idle in transaction'"), active: q("state='active'") };
};
const report: Record<string, unknown> = { crm_delay_ms: DELAY, pool_max_conns: process.env.COPILOT_POOL_MAX ?? 'unset' };
test.afterAll(() => { fs.writeFileSync(`${process.env.E2E_OUT ?? '/tmp'}/cp06-capacity.json`, JSON.stringify(report, null, 2)); console.log('CP06', JSON.stringify(report)); });

const ask = (api: Api, text: string) => api.post(`${A}/conversations/${st.conv}/copilot/messages`, { text, company_id: st.company, client_request_id: `cp6-${env.run}-${Math.random().toString(36).slice(2)}` });

test('CP06-a baseline e leitura do CRM lento: conexões presas por pergunta e efeito sobre uma requisição sem relação', async ({ browser }) => {
  const askers = [await open(browser, 'AGENT1'), await open(browser, 'ADMINA')];
  const prober = await open(browser, 'AGENT2');
  const probe = () => timed(() => prober.api.get(`${A}/inbox/conversations?limit=20`));
  const base = []; for (let i = 0; i < 8; i++) base.push((await probe()).ms);
  report.baseline_probe_ms = { min: Math.min(...base), max: Math.max(...base) };
  report.baseline_conns = conns();

  await ctl('/crm/mode', { delayMs: DELAY });
  // the replies are consumed in arrival order: both first model calls (tool call) arrive before either CRM read returns, then both second calls (text)
  await geminiScript([...askers.map(() => ({ calls: [{ name: 'list_company_tickets', args: { scope: 'active' } }] })), ...askers.map(() => ({ text: 'Há um chamado aberto.' }))]);
  const asks = askers.map((a) => timed(() => ask(a.api, 'Há chamado aberto?')));
  await new Promise((r) => setTimeout(r, 2500));
  report.during_ask = { conns: conns(), probe_ms: [(await probe()).ms, (await probe()).ms, (await probe()).ms] };
  report.ask_results = await Promise.all(asks);
  await ctl('/crm/mode', { delayMs: 0 });
  report.after_ask_conns = conns();
  expect(true).toBe(true);
});

test('CP06-b confirmações em paralelo com o CRM lento: conexões presas durante a escrita e efeito sobre uma requisição sem relação', async ({ browser }) => {
  const people = [await open(browser, 'AGENT1'), await open(browser, 'ADMINA')];
  const prober = await open(browser, 'AGENT2');
  const props: any[] = [];
  for (const p of people) {
    await geminiScript([{ calls: [{ name: 'propose_ticket_followup', args: { external_ticket_id: st.ticket, text: `Nota de capacidade ${Math.random().toString(36).slice(2)}`, private: true } }] }, { text: 'Preparei a nota.' }]);
    const r = await ask(p.api, 'Registre uma nota privada');
    expect(r.status, JSON.stringify(r.body)).toBe(200);
    props.push(r.body.proposals[0]);
  }
  const probe = () => timed(() => prober.api.get(`${A}/inbox/conversations?limit=20`));
  await ctl('/crm/mode', { delayMs: DELAY });
  const confirms = people.map((p, i) => timed(() => p.api.post(`${A}/conversations/${st.conv}/copilot/proposals/${props[i].id}/confirm`, { payload_hash: props[i].payload_hash, company_id: st.company, client_request_id: `cp6c-${env.run}-${i}-${Math.random().toString(36).slice(2)}` })));
  await new Promise((r) => setTimeout(r, 2500));
  report.during_confirm = { conns: conns(), probe_ms: [(await probe()).ms, (await probe()).ms, (await probe()).ms] };
  report.confirm_results = await Promise.all(confirms);
  await ctl('/crm/mode', { delayMs: 0 });
  report.after_confirm_conns = conns();
});
