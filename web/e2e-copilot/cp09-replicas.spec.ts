import { execFileSync } from 'node:child_process';
import fs from 'node:fs';
import { test, expect, type Browser, type BrowserContext } from '@playwright/test';
import { ctl, env, geminiReset, geminiScript, person, session, setHubAgentKeys, T } from './support';

// CP.09 §9 — revocation seen across TWO real api replicas (same binary, same PostgreSQL, same simulators; the second is started by scripts/e2e-replica.sh).
// The administrator revokes on replica A; the Hub agent's change stream is attached to replica B. The signal is the pg_notify 'omnira_hub_access' (migration 243) that every
// process LISTENs to, so B must announce `event: access` to ITS OWN stream, and B must refuse the agent afterwards; a Copilot answer in flight on B must not write to the CRM.
// Runs only with COPILOT_REPLICAS=1 against a kept stack (`scripts/e2e-journeys.sh --copilot --keep --no-rollback`); simulators only, no real provider.
test.skip(!process.env.COPILOT_REPLICAS, 'two-replica measurement: set COPILOT_REPLICAS=1');

const A = T(env.ta);
const OUT = process.env.E2E_OUT ?? '/tmp';
const st = new Proxy({} as { conv: string; company: string; ticket: string }, { get: (_t, k) => JSON.parse(fs.readFileSync(`${OUT}/copilot-state.json`, 'utf8'))[k as string] });
const PORT_B = Number(process.env.COPILOT_REPLICA_PORT ?? 18_900 + Math.floor(Math.random() * 90));
const ctxs: BrowserContext[] = [];
const pids: number[] = [];
const open = async (browser: Browser, who: Parameters<typeof session>[1]) => { const x = await session(browser, who); ctxs.push(x.ctx); return x; };
const ACTING = { 'X-Omnira-Acting-As': `hub:${env.hub}` };

test.beforeAll(() => { pids.push(Number(execFileSync('../scripts/e2e-replica.sh', [String(PORT_B)], { encoding: 'utf8', env: process.env }).trim())); });
test.afterAll(async () => {
  for (const c of ctxs) await c.close().catch(() => {});
  for (const p of pids) { try { process.kill(p, 'SIGKILL'); } catch { /* gone */ } }
});

/** Opens the Hub change stream on a replica and records when each `event: access` frame arrives. */
async function watchAccess(ctx: BrowserContext, port: number) {
  const cookie = (await ctx.cookies()).map((c) => `${c.name}=${c.value}`).join('; ');
  const ac = new AbortController();
  const seen: number[] = [];
  let ready: () => void; const connected = new Promise<void>((r) => { ready = r; });
  void (async () => {
    const res = await fetch(`http://127.0.0.1:${port}/api/v1/hubs/${env.hub}/events`, { headers: { cookie, Origin: env.base, Accept: 'text/event-stream' }, signal: ac.signal });
    ready();
    const reader = res.body!.getReader();
    const dec = new TextDecoder();
    let buf = '';
    for (;;) {
      const { value, done } = await reader.read();
      if (done) break;
      buf += dec.decode(value, { stream: true });
      let i: number;
      while ((i = buf.indexOf('\n\n')) >= 0) { const frame = buf.slice(0, i); buf = buf.slice(i + 2); if (/^event: access$/m.test(frame)) seen.push(Date.now()); }
    }
  })().catch(() => {});
  await connected;
  await new Promise((r) => setTimeout(r, 500));
  return { seen, close: () => ac.abort() };
}

test('CJ28 revogação com duas réplicas: o administrador revoga na A; a B anuncia no seu próprio fluxo e recusa o agente; a resposta em voo na B não escreve no CRM (tempos medidos)', async ({ browser }) => {
  test.setTimeout(180_000);
  const op = await open(browser, 'OPERATOR');
  const hub = await open(browser, 'HUBAGENT');
  const timings: Record<string, unknown> = { replica_b_port: PORT_B };
  const askOnB = (text: string) => hub.ctx.request.fetch(`http://127.0.0.1:${PORT_B}/api/v1${A}/conversations/${st.conv}/copilot/messages`, {
    method: 'POST', headers: { Origin: env.base, 'content-type': 'application/json', ...ACTING },
    data: JSON.stringify({ text, company_id: st.company, client_request_id: `cp9r-${env.run}-${Math.random().toString(36).slice(2)}` }), failOnStatusCode: false, timeout: 60_000,
  });
  try {
    for (const scenario of ['idle', 'external-operation-in-flight'] as const) {
      setHubAgentKeys();
      await geminiReset();
      await ctl('/gemini/mode', { down: false, delayMs: 0 });
      // both replicas admit the agent before the revocation
      const before = await hub.ctx.request.fetch(`http://127.0.0.1:${PORT_B}/api/v1${A}/conversations/${st.conv}/copilot/status`, { headers: { Origin: env.base, ...ACTING }, failOnStatusCode: false });
      expect(before.status(), `${scenario}: replica B admits the agent before the revocation`).toBe(200);
      const watch = await watchAccess(hub.ctx, PORT_B);
      const notes0 = (await ctl('/crm/notes')).length;
      let inflight: Promise<{ status: () => number }> | null = null;
      if (scenario === 'external-operation-in-flight') {
        await ctl('/gemini/mode', { down: false, delayMs: 6_000 });
        await geminiScript([{ calls: [{ name: 'propose_ticket_followup', args: { external_ticket_id: st.ticket, text: 'CP09-R: nota em voo', private: true } }] }, { text: 'CP09-R: RESPOSTA EM VOO' }]);
        inflight = askOnB('Registre uma nota privada no chamado');
        await new Promise((r) => setTimeout(r, 1_500));
      }
      const t0 = Date.now();
      const rv = await op.api.put(`/hubs/${env.hub}/access/agents/${person('HUBAGENT').id}/instances/${env.ta}`, { mode: 'none' });
      expect(rv.status, JSON.stringify(rv.body)).toBe(204);
      const deadline = t0 + 20_000;
      while (watch.seen.length === 0 && Date.now() < deadline) await new Promise((r) => setTimeout(r, 50));
      expect(watch.seen.length, `${scenario}: replica B announced the revocation on its own stream`).toBeGreaterThan(0);
      const signalMs = watch.seen[0] - t0;
      const after = await hub.ctx.request.fetch(`http://127.0.0.1:${PORT_B}/api/v1${A}/conversations/${st.conv}/copilot/status`, { headers: { Origin: env.base, ...ACTING }, failOnStatusCode: false });
      expect(after.status(), `${scenario}: replica B refuses the agent after the revocation`).toBeGreaterThanOrEqual(403);
      let inflightStatus: number | null = null;
      if (inflight) { inflightStatus = (await inflight).status(); expect(inflightStatus, 'the in-flight ask ends as the refusal a stranger gets (404), not as a server error').toBe(404); await new Promise((r) => setTimeout(r, 1_000)); }
      expect((await ctl('/crm/notes')).length, `${scenario}: nothing written to the CRM`).toBe(notes0);
      timings[scenario] = { signal_on_replica_b_ms: signalMs, refused_status: after.status(), inflight_answer_status: inflightStatus };
      watch.close();
      expect(signalMs, `${scenario}: ${signalMs} ms`).toBeLessThan(12_000);
    }
  } finally {
    setHubAgentKeys();
    await ctl('/gemini/mode', { down: false, delayMs: 0 });
    fs.writeFileSync(`${OUT}/cp09-replicas.json`, JSON.stringify(timings, null, 2));
  }
});
