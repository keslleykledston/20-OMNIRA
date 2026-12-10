import { execFileSync } from 'node:child_process';
import fs from 'node:fs';
import { test, expect, type Browser, type BrowserContext } from '@playwright/test';
import { ctl, env, geminiRequests, geminiReset, geminiScript, person, session, setup, sql, T } from './support';

// CP.08 — TWO real replicas of the api (same binary, same PostgreSQL, same simulators; the second is started by scripts/e2e-replica.sh from the environment of the first)
// and SIGTERM during a confirmation. Runs only with COPILOT_REPLICAS=1 against a stack kept by `scripts/e2e-journeys.sh --copilot --keep --no-rollback` (it needs the state file
// CJ00 left). Everything is the throwaway stack: simulated Gemini, simulated CRM, no real provider, no real customer.
test.skip(!process.env.COPILOT_REPLICAS, 'two-replica measurement: set COPILOT_REPLICAS=1');

const A = T(env.ta);
const OUT = process.env.E2E_OUT ?? '/tmp';
// read LAZILY: CJ00 (earlier in the same run) is what creates the state file, so it must not be read when this module loads
const st = new Proxy({} as { conv: string; company: string; ticket: string }, { get: (_t, k) => JSON.parse(fs.readFileSync(`${OUT}/copilot-state.json`, 'utf8'))[k as string] });
const PORT_B = Number(process.env.COPILOT_REPLICA_PORT ?? 18_700 + Math.floor(Math.random() * 200));
const REPORT = `${OUT}/cp08-replicas.json`;
const report: Record<string, unknown> = { replica_port: PORT_B };
const ctxs: BrowserContext[] = [];
const open = async (browser: Browser, who: Parameters<typeof session>[1]) => { const x = await session(browser, who); ctxs.push(x.ctx); return x; };
const pids: number[] = [];
const alive = (pid: number) => { try { process.kill(pid, 0); return true; } catch { return false; } };

const startReplica = (port: number, extra: string[] = []): number => {
  const pid = Number(execFileSync('../scripts/e2e-replica.sh', [String(port), ...extra], { encoding: 'utf8', env: process.env }).trim());
  pids.push(pid);
  return pid;
};
const waitDead = async (pid: number, ms = 60_000) => { const t0 = Date.now(); while (alive(pid) && Date.now() - t0 < ms) await new Promise((r) => setTimeout(r, 200)); return !alive(pid); };

/** The same signed-in browser session, talking to a replica DIRECTLY (cookies are not scoped by port; the Origin is the web app's, as the browser would send). */
const at = (ctx: BrowserContext, port: number) => {
  const call = async (method: string, path: string, data?: unknown) => {
    const res = await ctx.request.fetch(`http://127.0.0.1:${port}/api/v1${path}`, {
      method, headers: { Origin: env.base, ...(data !== undefined ? { 'content-type': 'application/json' } : {}) }, data: data === undefined ? undefined : JSON.stringify(data), failOnStatusCode: false, timeout: 90_000,
    }).catch((e) => ({ status: () => -1, text: async () => String(e) }) as any);
    const text = await res.text();
    let body: any = text; try { body = JSON.parse(text); } catch { /* not json */ }
    return { status: res.status() as number, body };
  };
  return { get: (p: string) => call('GET', p), post: (p: string, d?: unknown) => call('POST', p, d ?? {}) };
};
const rid = (tag: string) => `cp8-${env.run}-${tag}-${Math.random().toString(36).slice(2, 8)}`;
const msgsPath = () => `${A}/conversations/${st.conv}/copilot/messages`;
const sessionPath = () => `${A}/conversations/${st.conv}/copilot/session?company_id=${st.company}`;
const confirmPath = (id: string) => `${A}/conversations/${st.conv}/copilot/proposals/${id}/confirm`;
const notes = async () => (await ctl('/crm/notes')) as any[];
const proposeFollowup = async (api: { post: (p: string, d?: unknown) => Promise<any> }, text: string) => {
  await geminiScript([{ calls: [{ name: 'propose_ticket_followup', args: { external_ticket_id: st.ticket, text, private: true } }] }, { text: 'Preparei uma nota privada para você revisar.' }]);
  const r = await api.post(msgsPath(), { text: 'Registre uma nota privada', company_id: st.company, client_request_id: rid('prop') });
  expect(r.status, JSON.stringify(r.body)).toBe(200);
  return r.body.proposals[0] as { id: string; payload_hash: string };
};

test.beforeAll(() => { startReplica(PORT_B); });
test.afterAll(async () => {
  for (const c of ctxs) await c.close().catch(() => {});
  for (const p of pids) if (alive(p)) { try { process.kill(p, 'SIGKILL'); } catch { /* gone */ } }
  // merge with what earlier runs of this spec on the same stack measured (a -g re-run of one test must not erase the others)
  const prev = fs.existsSync(REPORT) ? JSON.parse(fs.readFileSync(REPORT, 'utf8')) : {};
  fs.writeFileSync(REPORT, JSON.stringify({ ...prev, ...report }, null, 2));
  console.log('CP08', JSON.stringify(report));
});
test.beforeEach(async () => { await geminiReset(); await ctl('/crm/mode', { down: false, delayMs: 0 }); await ctl('/gemini/mode', { down: false }); });

test('R1 sessão e idempotência entre réplicas: a mesma pergunta (mesmo client_request_id) enviada às DUAS réplicas ao mesmo tempo grava UMA resposta; as duas réplicas enxergam a mesma sessão', async ({ browser }) => {
  const u = await open(browser, 'AGENT1');
  const B = at(u.ctx, PORT_B);
  await geminiScript([{ text: 'Resposta única.' }, { text: 'Resposta única.' }]);
  const body = { text: 'Qual é o estado do atendimento? (r1)', company_id: st.company, client_request_id: rid('idem') };
  const [a, b] = await Promise.all([u.api.post(msgsPath(), body), B.post(msgsPath(), body)]);
  report.r1 = { a: a.status, b: b.status, same_message: a.body?.message?.id === b.body?.message?.id, model_calls: (await geminiRequests()).length };
  expect([a.status, b.status], JSON.stringify({ a: a.body, b: b.body })).toEqual([200, 200]);
  expect(a.body.message.id, 'both replicas return the ONE stored answer').toBe(b.body.message.id);
  const viaA = (await u.api.get(sessionPath())).body, viaB = (await B.get(sessionPath())).body;
  expect(viaB.session_id).toBe(viaA.session_id);
  expect(viaB.messages.map((m: any) => m.id)).toEqual(viaA.messages.map((m: any) => m.id));
  expect(viaA.messages.filter((m: any) => m.role === 'assistant' && m.text === 'Resposta única.').length, 'stored once').toBe(1);
});

test('R2 orçamento de IA global: esgotado no PostgreSQL, as DUAS réplicas recusam antes de chamar o provedor', async ({ browser }) => {
  const u = await open(browser, 'AGENT1');
  const B = at(u.ctx, PORT_B);
  setup(`UPDATE ai_budget_limits SET max_tokens = 1 WHERE tenant_id IS NULL AND set_by = 'operator' AND period = 'month'`);
  try {
    const mk = () => ({ text: 'r2 orçamento', company_id: st.company, client_request_id: rid('bud') });
    const [a, b] = [await u.api.post(msgsPath(), mk()), await B.post(msgsPath(), mk())];
    report.r2 = { a: [a.status, a.body?.code], b: [b.status, b.body?.code], provider_calls: (await geminiRequests()).length };
    expect([a.status, a.body.code]).toEqual([503, 'no_budget']);
    expect([b.status, b.body.code]).toEqual([503, 'no_budget']);
    expect((await geminiRequests()).length, 'no provider call on either replica').toBe(0);
  } finally {
    setup(`UPDATE ai_budget_limits SET max_tokens = 5000000 WHERE tenant_id IS NULL AND set_by = 'operator' AND period = 'month'`);
  }
});

test('R3 confirmação simultânea nas duas réplicas: a nota chega ao CRM UMA vez (a transição proposed→executing é atômica no banco)', async ({ browser }) => {
  const u = await open(browser, 'AGENT1');
  const B = at(u.ctx, PORT_B);
  const prop = await proposeFollowup(u.api, `Nota R3 ${Math.random().toString(36).slice(2, 8)}`);
  const before = (await notes()).length;
  await ctl('/crm/mode', { delayMs: 2500 });
  const body = () => ({ payload_hash: prop.payload_hash, company_id: st.company, client_request_id: rid('conf') });
  const [a, b] = await Promise.all([u.api.post(confirmPath(prop.id), body()), B.post(confirmPath(prop.id), body())]);
  await ctl('/crm/mode', { delayMs: 0 });
  const after = (await u.api.get(sessionPath())).body.proposals.find((p: any) => p.id === prop.id);
  report.r3 = { a: a.status, b: b.status, notes_added: (await notes()).length - before, state: after.state };
  expect([a.status, b.status].sort(), JSON.stringify({ a: a.body, b: b.body })).toEqual([200, 409]);
  expect((await notes()).length - before, 'exactly one write reached the CRM').toBe(1);
  expect(after.state).toBe('done');
});

test('R4 revogação vista pelas duas réplicas: sem a chave copilot.use do papel, as duas recusam (a autorização vive no banco, não na memória do processo)', async ({ browser }) => {
  const u = await open(browser, 'AGENT2');
  const B = at(u.ctx, PORT_B);
  const me = person('AGENT2').id;
  const role = setup(`SELECT string_agg(DISTINCT r.id::text, ',') FROM memberships m JOIN roles r ON r.id = m.role_id WHERE m.user_id = '${me}' AND m.tenant_id = '${env.ta}'`);
  const roles = role.split(',').filter(Boolean);
  test.skip(roles.length === 0, 'could not resolve the role of the test agent');
  const idList = roles.map((r) => `'${r}'`).join(',');
  const had = setup(`SELECT count(*) FROM role_permissions WHERE permission_key = 'copilot.use' AND role_id IN (${idList})`);
  setup(`DELETE FROM role_permissions WHERE permission_key = 'copilot.use' AND role_id IN (${idList})`);
  try {
    const [a, b] = [await u.api.get(`${A}/conversations/${st.conv}/copilot/status`), await B.get(`${A}/conversations/${st.conv}/copilot/status`)];
    report.r4 = { had_key_rows: had, a: a.status, b: b.status };
    expect(a.status).toBeGreaterThanOrEqual(403);
    expect(b.status).toBeGreaterThanOrEqual(403);
  } finally {
    for (const r of roles) setup(`INSERT INTO role_permissions (role_id, permission_key) VALUES ('${r}', 'copilot.use') ON CONFLICT DO NOTHING`);
  }
});

test('R5 limite de 20 perguntas por minuto: MEDIDO por processo, não global — 20 em cada réplica passam, a 21ª de cada uma recebe 429', async ({ browser }) => {
  const u = await open(browser, 'AGENT2');
  const B = at(u.ctx, PORT_B);
  // a refused company: the limiter runs BEFORE the model, and no AI is paid for
  const bad = '00000000-0000-4000-8000-000000000bad';
  const burst = async (post: (p: string, d?: unknown) => Promise<{ status: number }>, n: number) => {
    let limited = 0, passed = 0;
    for (let i = 0; i < n; i++) { const r = await post(msgsPath(), { text: 'ping', company_id: bad, client_request_id: rid('rl') }); if (r.status === 429) limited++; else passed++; }
    return { passed, limited };
  };
  await new Promise((r) => setTimeout(r, 61_000)); // a clean minute for this person on both processes
  const onA = await burst(u.api.post, 22), onB = await burst(B.post, 22);
  report.r5 = { replica_a: onA, replica_b: onB, accepted_in_one_minute: onA.passed + onB.passed };
  expect(onA.limited).toBeGreaterThan(0);
  expect(onB.limited).toBeGreaterThan(0);
  expect(onA.passed + onB.passed, 'the per-process limiter is NOT a global cap: the person got through ~20 per replica').toBeGreaterThan(20);
  expect((await geminiRequests()).length).toBe(0);
});

test('R6 SIGTERM com o CRM mais rápido que a janela de 10 s do servidor: a confirmação em voo termina, grava a nota UMA vez e a réplica sai', async ({ browser }) => {
  const u = await open(browser, 'AGENT1');
  const port = PORT_B + 1;
  const pid = startReplica(port); // the http drain is a fixed 10 s (httpserver.Shutdown); OMNIRA_GRACEFUL_SHUTDOWN does not shorten or extend it
  const R = at(u.ctx, port);
  const prop = await proposeFollowup(R, `Nota R6 ${Math.random().toString(36).slice(2, 8)}`);
  const before = (await notes()).length;
  await ctl('/crm/mode', { delayMs: 4000 });
  const inflight = R.post(confirmPath(prop.id), { payload_hash: prop.payload_hash, company_id: st.company, client_request_id: rid('term') });
  await new Promise((r) => setTimeout(r, 1200));
  const sigAt = new Date().toISOString();
  process.kill(pid, 'SIGTERM');
  const res = await inflight;
  await ctl('/crm/mode', { delayMs: 0 });
  const exited = await waitDead(pid);
  const after = (await u.api.get(sessionPath())).body.proposals.find((p: any) => p.id === prop.id);
  report.r6 = { signal: 'SIGTERM', signal_at: sigAt, confirm_status: res.status, exited, notes_added: (await notes()).length - before, state: after?.state };
  expect(res.status, JSON.stringify(res.body)).toBe(200);
  expect(exited, 'the replica exits after draining').toBe(true);
  expect((await notes()).length - before).toBe(1);
  expect(after.state).toBe('done');
});

test('R7 SIGTERM com o CRM mais lento que a janela de 10 s do servidor: a execução termina como INCERTA (não como feita), nada é repetido sozinho nem pela outra réplica', async ({ browser }) => {
  const u = await open(browser, 'AGENT1');
  const port = PORT_B + 2;
  const pid = startReplica(port);
  const R = at(u.ctx, port);
  const prop = await proposeFollowup(R, `Nota R7 ${Math.random().toString(36).slice(2, 8)}`);
  const before = (await notes()).length;
  await ctl('/crm/mode', { delayMs: 15_000 });
  const inflight = R.post(confirmPath(prop.id), { payload_hash: prop.payload_hash, company_id: st.company, client_request_id: rid('cut') });
  await new Promise((r) => setTimeout(r, 1200));
  process.kill(pid, 'SIGTERM');
  const res = await inflight; // the connection is cut when the process leaves
  const exited = await waitDead(pid, 40_000);
  // the CRM simulator answers the request it already received after its delay: whether the note exists is exactly what the person has to CHECK, and what we must never do is send it again
  await new Promise((r) => setTimeout(r, 16_000));
  await ctl('/crm/mode', { delayMs: 0 });
  const mid = (await u.api.get(sessionPath())).body.proposals.find((p: any) => p.id === prop.id);
  const retry = await u.api.post(confirmPath(prop.id), { payload_hash: prop.payload_hash, company_id: st.company, client_request_id: rid('retry') });
  const retryB = await at(u.ctx, PORT_B).post(confirmPath(prop.id), { payload_hash: prop.payload_hash, company_id: st.company, client_request_id: rid('retryB') });
  const added = (await notes()).length - before;
  report.r7 = { in_flight_status: res.status, exited, state_after_cut: mid?.state, retry_on_other_replica: retry.status, retry_on_second: retryB.status, notes_added: added };
  expect(exited).toBe(true);
  expect(['executing', 'uncertain', 'done'], 'the state is preserved, never reset to proposed').toContain(mid.state);
  if (mid.state !== 'done') {
    expect(retry.status, 'not re-run automatically or by hand while the outcome is unknown').toBe(409);
    expect(retryB.status).toBe(409);
  }
  expect(added, 'at most the ONE write that was already in flight').toBeLessThanOrEqual(1);
});

test('R8 processo MORTO no meio da confirmação (SIGKILL: o que o orquestrador faz quando o prazo de parada acaba): a proposta fica em execução, o cliente perde a conexão e NADA é repetido por ninguém', async ({ browser }) => {
  const u = await open(browser, 'AGENT1');
  const port = PORT_B + 3;
  const pid = startReplica(port);
  const R = at(u.ctx, port);
  const prop = await proposeFollowup(R, `Nota R8 ${Math.random().toString(36).slice(2, 8)}`);
  const before = (await notes()).length;
  await ctl('/crm/mode', { delayMs: 5000 });
  const inflight = R.post(confirmPath(prop.id), { payload_hash: prop.payload_hash, company_id: st.company, client_request_id: rid('kill') });
  await new Promise((r) => setTimeout(r, 1500));
  const killAt = new Date().toISOString();
  process.kill(pid, 'SIGKILL');
  const res = await inflight;
  await new Promise((r) => setTimeout(r, 6000)); // the simulator finishes the request it had already received
  await ctl('/crm/mode', { delayMs: 0 });
  const mid = (await u.api.get(sessionPath())).body.proposals.find((p: any) => p.id === prop.id);
  const retryA = await u.api.post(confirmPath(prop.id), { payload_hash: prop.payload_hash, company_id: st.company, client_request_id: rid('rA') });
  const retryB = await at(u.ctx, PORT_B).post(confirmPath(prop.id), { payload_hash: prop.payload_hash, company_id: st.company, client_request_id: rid('rB') });
  const added = (await notes()).length - before;
  report.r8 = { signal: 'SIGKILL', signal_at: killAt, in_flight_status: res.status, state_after_kill: mid?.state, retry_on_replica_a: retryA.status, retry_on_replica_b: retryB.status, notes_added: added };
  expect(res.status, 'the client lost the connection').toBeLessThan(0);
  expect(mid.state, 'the in-flight execution is preserved as executing (becomes uncertain after its expiry), never back to proposed').toBe('executing');
  expect(retryA.status).toBe(409);
  expect(retryB.status).toBe(409);
  expect(added, 'only the write that was already in flight, never a second one').toBeLessThanOrEqual(1);
});

test('R9 conexões durante a leitura do CRM lento: com o pool da réplica em 2 e SEM teto do assistente, duas perguntas simultâneas não prendem nenhuma conexão e uma requisição sem relação continua rápida', async ({ browser }) => {
  const u1 = await open(browser, 'AGENT1');
  const u2 = await open(browser, 'ADMINA');
  const port = PORT_B + 4;
  const base = process.env.E2E_APPDB ?? '';
  expect(base, 'E2E_APPDB comes from the env.sh of the kept stack').not.toBe('');
  const pool2 = `${base}${base.includes('?') ? '&' : '?'}pool_max_conns=2&application_name=replica-r9`;
  startReplica(port, [`OMNIRA_DATABASE_URL=${pool2}`, 'OMNIRA_COPILOT_CRM_CONCURRENCY=0']);
  const askers = [at(u1.ctx, port), at(u2.ctx, port)];
  const prober = at(u1.ctx, port);
  const q = (where: string) => Number(sql(`SELECT count(*) FROM pg_stat_activity WHERE datname=current_database() AND usename='omnira_app' AND ${where}`));
  // CP.09 evidence for an intermittent miss (cause NOT proven; hypothesis: residue of R8's SIGKILL): who holds the transaction, since when, doing what. Existing observability only (pg_stat_activity).
  const who = () => { try { return JSON.parse(sql(`SELECT coalesce(json_agg(json_build_object('pid',pid,'app',application_name,'state',state,'xact_age_s',round(extract(epoch from now()-xact_start)::numeric,1),'state_age_s',round(extract(epoch from now()-state_change)::numeric,1),'backend_age_s',round(extract(epoch from now()-backend_start)::numeric,1),'wait',wait_event,'client_port',client_port,'query',left(query,160))),'[]') FROM pg_stat_activity WHERE datname=current_database() AND usename='omnira_app' AND pid<>pg_backend_pid() AND (state<>'idle' OR xact_start IS NOT NULL)`) || '[]'); } catch { return 'unavailable'; } };
  const residueBefore = who();
  const timed = async <T extends { status: number }>(fn: () => Promise<T>) => { const t0 = Date.now(); const r = await fn(); return { ms: Date.now() - t0, status: r.status }; };
  const probe = () => timed(() => prober.get(`${A}/conversations/${st.conv}/copilot/status`));
  const baseline = await probe();
  await ctl('/crm/mode', { delayMs: 6000 });
  await geminiScript([...askers.map(() => ({ calls: [{ name: 'list_company_tickets', args: { scope: 'active' } }] })), ...askers.map(() => ({ text: 'Há um chamado aberto.' }))]);
  const asks = askers.map((a) => timed(() => a.post(msgsPath(), { text: 'Há chamado aberto? (r9)', company_id: st.company, client_request_id: rid('cap') })));
  await new Promise((r) => setTimeout(r, 2500));
  const during = { at: new Date().toISOString(), idle_in_tx: q("state='idle in transaction'"), sessions: who(), probe_ms: [(await probe()).ms, (await probe()).ms, (await probe()).ms] };
  const results = await Promise.all(asks);
  await ctl('/crm/mode', { delayMs: 0 });
  report.r9 = { pool_max_conns: 2, crm_delay_ms: 6000, baseline_probe_ms: baseline.ms, residue_before: residueBefore, during, ask_results: results };
  expect(results.map((r) => r.status), JSON.stringify(results)).toEqual([200, 200]);
  expect(during.idle_in_tx, `a CRM READ holds no connection while the CRM answers (was 2 before CP.08); sessions: ${JSON.stringify(during.sessions)}; residue before: ${JSON.stringify(residueBefore)}`).toBe(0);
  expect(Math.max(...during.probe_ms), 'an unrelated request is not starved').toBeLessThan(2000);
});
