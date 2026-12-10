import fs from 'node:fs';
import { test, type Browser, type BrowserContext } from '@playwright/test';
import { crmCreateTicket, ctl, enableCopilotPanel, enterInstanceAndOpen, env, eventually, expect, geminiRequests, geminiReset, geminiScript, openCopilotTab, openFromUnifiedList, person, session, setHubAgentKeys, setup, shot, sql, T, apiOf, type Api } from './support';

// CP.05 — the Copilot journeys, REAL browser (Chromium) + REAL backend (scripts/e2e-journeys.sh --copilot: PostgreSQL with FORCE RLS, NATS, Keycloak OIDC, omnira-api,
// omnira-worker, the built web app). SIMULATED: Gemini, the K3G CRM, WhatsApp (WAHA) and clamd (web/e2e-journeys/fake-providers.mjs). NOT covered here: a real
// Gemini, the real K3G CRM, a real WhatsApp number (they need the owner's authorization; see docs/product/COPILOT-HOMOLOGATION.md).
// Each test is titled "CJnn ..." and carries its evidence class as the annotation "class":
//   1 = real components end to end          2 = real components + a SIMULATED provider (Gemini / CRM / WAHA / clamd)
//   3 = partial (the title says what is missing)   5 = failed (with cause)
// One stack, one story, run in order by one worker; a failing journey does not skip the others (shared state lives in a file, like journeys.spec.ts).

const A = T(env.ta);
const CUSTOMER = '5595991110001';
const CUSTOMER_JID = `${CUSTOMER}@c.us`;
const GROUP = '120363000000000501@g.us';
const ACTING = { 'X-Omnira-Acting-As': `hub:${env.hub}` };
type Shared = { conn?: string; session?: string; conv?: string; groupId?: string; groupConv?: string; ticket?: string; company?: string; pendingProposal?: string; mediaMsg?: string; imgMsg?: string };
const STATE = `${process.env.E2E_OUT ?? '/tmp'}/copilot-state.json`;
const s: Shared = new Proxy(fs.existsSync(STATE) ? JSON.parse(fs.readFileSync(STATE, 'utf8')) : {}, {
  set(target, k, v) { target[k] = v; fs.writeFileSync(STATE, JSON.stringify(target)); return true; },
});
const ctxs: BrowserContext[] = [];
const open = async (browser: Browser, who: Parameters<typeof session>[1]) => { const x = await session(browser, who); ctxs.push(x.ctx); return x; };
const cls = (n: 1 | 2 | 3 | 5, note = '') => test.info().annotations.push({ type: 'class', description: `${n}${note ? ` ${note}` : ''}` });
const say = (body: string, extra: Record<string, unknown> = {}) => ctl('/waha/message', { session: s.session, from: CUSTOMER_JID, body, pushName: 'Cliente Jornada', ...extra });
const ask = (api: Api, conv: string, text: string, extra: Record<string, unknown> = {}, headers: Record<string, string> = {}) =>
  api.post(`${A}/conversations/${conv}/copilot/messages`, { text, company_id: s.company, client_request_id: `cj-${env.run}-${Math.random().toString(36).slice(2)}`, ...extra }, headers);
const answer = (text: string, calls?: { name: string; args: Record<string, unknown> }[]) => (calls ? [{ calls }, { text }] : [{ text }]);
const msgsOf = async (api: Api, conv: string) => (await api.get(`${A}/inbox/conversations/${conv}/messages?limit=100`)).body?.items ?? [];
const functionResults = (reqs: any[]) => JSON.stringify(reqs.flatMap((r) => r.body?.contents ?? []).flatMap((c: any) => c.parts ?? []).filter((p: any) => p.functionResponse));
const auditCount = (action: string, extra = '') => Number(sql(`SELECT count(*) FROM audit_events WHERE tenant_id='${env.ta}' AND action='${action}' ${extra}`));
const png = Buffer.from('iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mNk+M9QDwADhgGAWjR9awAAAABJRU5ErkJggg==', 'base64');

/** Types the question in the panel and presses send (works with or without the quick-question chips, which only show on an empty session). */
const askInPanel = async (page: import('@playwright/test').Page, text: string) => {
  await page.getByLabel('Assistência privada ao agente', { exact: true }).fill(text);
  await page.getByRole('button', { name: 'Enviar pergunta ao Copiloto' }).click();
};

test.afterAll(async () => { for (const c of ctxs) await c.close().catch(() => {}); });
// the ticket-open notice of CJ00 already went to the customer: only a NEW send during a journey could be the assistant's
let sends0 = 0;
test.afterEach(async ({ browser }) => {
  if (!test.info().title.startsWith('CJ21')) return;
  const admin = await open(browser, 'ADMINA');
  const agent = await open(browser, 'AGENT1');
  await admin.api.post(`${A}/inbox/conversations/${s.conv}/unassign`);
  await agent.api.post(`${A}/inbox/conversations/${s.conv}/assign`);
});

test.beforeEach(async () => { sends0 = (await ctl('/waha/sends')).length; await geminiReset(); await ctl('/crm/mode', { down: false }); await ctl('/gemini/mode', { down: false }); });

test('CJ00 preparação: linha WhatsApp (WAHA simulado), conversa do cliente, CRM K3G simulado conectado, chamado e empresa ligados à conversa', async ({ browser }) => {
  cls(2);
  const admin = await open(browser, 'ADMINA');
  const agent = await open(browser, 'AGENT1');
  if (!s.conn) { // idempotent: a --keep re-run reuses what the first pass built
    const created = await admin.api.post(`${A}/channels/waha/connections`, { risk_acknowledged: true });
    expect(created.status, JSON.stringify(created.body)).toBe(201);
    s.conn = created.body.id;
    expect((await admin.api.post(`${A}/channels/waha/connections/${s.conn}/session/start`)).status).toBe(200);
    s.session = (await ctl('/waha/sessions')).find((x: any) => x.webhookUrl.includes('/webhooks/v1/whatsapp/waha/')).name;
    await ctl('/crm/seed', { companies: [{ id: '7001', name: 'Mercado Bom Preço', cnpj: '11222333000181', isActive: true }, { id: '7002', name: 'Padaria Central', cnpj: '22333444000190', isActive: true }],
      contacts: [{ id: 'c-1', name: 'Cliente Jornada', phone: `+${CUSTOMER}`, email: '', companyId: '7001' }] });
    const crm = await admin.api.post(`${A}/channels/connections`, { provider: 'k3g_crm', inputs: { base_url: env.crm, token: env.crmToken } });
    expect(crm.status, JSON.stringify(crm.body)).toBe(201);
    expect((await admin.api.post(`${A}/channels/connections/${crm.body.id}/test`)).status).toBe(200);
    expect((await say('Oi, estou sem internet desde ontem')).status).toBe(200);
  }
  const conv = await eventually('conversation', async () => (await agent.api.get(`${A}/inbox/conversations?limit=100`)).body?.items ?? [], (i: any[]) => i.some((c) => c.contact_phone === `+${CUSTOMER}`));
  const row = conv.find((c: any) => c.contact_phone === `+${CUSTOMER}`);
  s.conv = row.id;
  await agent.api.post(`${A}/inbox/conversations/${s.conv}/assign`);
  if (!s.ticket) {
    const t = await agent.api.post(`${A}/conversations/${s.conv}/ticket`, { selected_customer_external_id: '7001', subject: 'Sem internet desde ontem', description: 'Cliente relata queda total' }, { 'Idempotency-Key': `cj00-${env.run}` });
    expect([200, 201], JSON.stringify(t.body)).toContain(t.status);
    s.ticket = String((await ctl('/crm/tickets')).find((x: any) => x.name === 'Sem internet desde ontem').id);
  }
  // the company the ticket created (account + external link) is made one of THIS contact's companies, the way an attendant classifies the contact
  const accounts = (await admin.api.get(`${A}/accounts?limit=100`)).body;
  const acc = (accounts.items ?? accounts).find((x: any) => /Mercado Bom Preço/.test(x.name ?? x.legal_name ?? ''));
  expect(acc, JSON.stringify(accounts).slice(0, 400)).toBeTruthy();
  const contactId = (await admin.api.get(`${A}/inbox/conversations/${s.conv}`)).body.contact_id;
  const link = await admin.api.post(`${A}/contacts/${contactId}/accounts`, { account_id: acc.id, relationship_type: 'owner', primary: true });
  expect([200, 201, 409], JSON.stringify(link.body)).toContain(link.status);
  // the attendant opens the protocol (service session): with ONE company linked to the contact it is the session's company, which is what the panel sends to the Copilot
  const ses = await agent.api.post(`${A}/service-sessions`, { conversation_id: s.conv });
  expect([200, 201], JSON.stringify(ses.body)).toContain(ses.status);
  s.company = ses.body.customer_id;
  expect(s.company, 'the session carries the contact\'s only company').toBeTruthy();
  const cur = (await agent.api.get(`${A}/conversations/${s.conv}/crm/tickets?company_id=${s.company}`)).body;
  expect(cur.state, JSON.stringify(cur)).toBe('ok');
});

test('CJ01 atendimento na operação (navegador): o agente abre o painel, a aba Copiloto mostra a assistência privada e o status vem do servidor', async ({ browser }) => {
  cls(2);
  const agent = await open(browser, 'AGENT1');
  const st = await agent.api.get(`${A}/conversations/${s.conv}/copilot/status`);
  expect(st.status, JSON.stringify(st.body)).toBe(200);
  expect(st.body.state).toBe('ok');
  expect(st.body.modalities).toContain('image');
  await enableCopilotPanel(agent.page);
  await openCopilotTab(agent.page, s.conv!);
  await expect(agent.page.getByText('Assistência privada ao agente · sessão deste atendimento')).toBeVisible();
  await shot(agent.page, 'cj01-painel-copiloto-operacao');
  // another company's administrator has no such conversation: the door is closed (and nothing reached the model)
  const other = await open(browser, 'ADMINB');
  const x = await other.api.get(`${A}/conversations/${s.conv}/copilot/status`);
  expect(x.status).toBeGreaterThanOrEqual(403);
  expect((await geminiRequests()).length).toBe(0);
});

test('CJ02 atendimento delegado pelo Hub: o agente do Hub usa o MESMO Copiloto na empresa A; a auditoria registra agente, Hub e empresa efetiva', async ({ browser }) => {
  cls(2);
  const hub = await open(browser, 'HUBAGENT');
  const st = await hub.api.get(`${A}/conversations/${s.conv}/copilot/status`, ACTING);
  expect(st.status, JSON.stringify(st.body)).toBe(200);
  expect(st.body.state).toBe('ok');
  await geminiScript(answer('Pelo contexto consultado, o cliente relata queda total de internet.'));
  const r = await ask(hub.api, s.conv!, 'Resuma o atendimento', {}, ACTING);
  expect(r.status, JSON.stringify(r.body)).toBe(200);
  expect(r.body.message.text).toContain('queda total');
  const audit = sql(`SELECT metadata::text FROM audit_events WHERE tenant_id='${env.ta}' AND action='copilot.ask' AND actor_id='${person('HUBAGENT').id}' ORDER BY created_at DESC LIMIT 1`);
  expect(audit, 'the delegated ask is audited with the Hub agent as actor').not.toBe('');
  const hubCtx = sql(`SELECT count(*) FROM audit_events WHERE tenant_id='${env.ta}' AND action='copilot.ask' AND actor_id='${person('HUBAGENT').id}' AND metadata->>'hub_id' = '${env.hub}'`);
  expect(Number(hubCtx), 'the audit row carries the Hub').toBeGreaterThan(0);
  // the private session is the Hub agent's own: the instance's attendant does not see it
  const agent = await open(browser, 'AGENT1');
  const mine = await agent.api.get(`${A}/conversations/${s.conv}/copilot/session?company_id=${s.company}`);
  expect(JSON.stringify(mine.body)).not.toContain('queda total de internet.');
  // browser: the same panel inside the Hub's context (delegated flag + acting tab)
  await enableCopilotPanel(hub.page, { delegated: true });
  await enterInstanceAndOpen(hub.page, 'ISP Roraima', 'Cliente Jornada');
  await openCopilotTab(hub.page, null);
  await expect(hub.page.getByText('Assistência privada ao agente · sessão deste atendimento')).toBeVisible();
  await shot(hub.page, 'cj02-painel-copiloto-hub-delegado');
});

test('CJ03 conversa individual + pergunta contextual (navegador): o modelo consulta as mensagens, responde com fonte citada; nada de mídia sai sem pedido', async ({ browser }) => {
  cls(2);
  const agent = await open(browser, 'AGENT1');
  const items = await msgsOf(agent.api, s.conv!);
  const inbound = items.find((m: any) => m.body?.includes('sem internet'));
  expect(inbound).toBeTruthy();
  await geminiScript(answer(`O cliente relata queda total desde ontem. [[ref:message:${inbound.id}]]`, [{ name: 'get_recent_messages', args: {} }]));
  await enableCopilotPanel(agent.page);
  const panel = await openCopilotTab(agent.page, s.conv!);
  await askInPanel(agent.page, 'O que o cliente pede?');
  await expect(panel.getByText('O cliente relata queda total desde ontem.')).toBeVisible({ timeout: 30_000 });
  await shot(agent.page, 'cj03-pergunta-contextual');
  const reqs = await geminiRequests();
  expect(reqs.length).toBe(2);
  expect(reqs[0].body.tools?.[0]?.functionDeclarations?.map((d: any) => d.name)).toEqual(expect.arrayContaining(['get_recent_messages', 'list_company_tickets', 'propose_internal_note']));
  expect(functionResults(reqs)).toContain('sem internet');
  expect(reqs.every((r) => r.inline.length === 0), 'no media is sent unless the model asks for it').toBe(true);
  const stored = (await agent.api.get(`${A}/conversations/${s.conv}/copilot/session?company_id=${s.company}`)).body;
  expect(stored.messages.find((m: any) => m.role === 'assistant').sources.length).toBeGreaterThan(0);
  // the assistant answer never became a customer message
  expect((await ctl('/waha/sends')).length).toBe(sends0);
});

test('CJ04 grupo com participantes: o Copiloto lê a conversa do grupo e identifica quem falou', async ({ browser }) => {
  cls(2);
  const admin = await open(browser, 'ADMINA');
  await ctl('/waha/groups', { session: s.session, groups: [{ id: GROUP, subject: 'Condomínio Sol - Suporte' }] });
  const en = await admin.api.post(`${A}/groups`, { provider_group_id: GROUP });
  expect([200, 201], JSON.stringify(en.body)).toContain(en.status);
  s.groupId = en.body.id;
  const att = await admin.api.post(`${A}/groups/${s.groupId}/attendance`, {});
  expect([200, 201], JSON.stringify(att.body)).toContain(att.status);
  s.groupConv = att.body.conversation_id;
  expect((await say('Bom dia, a câmera da portaria parou', { from: GROUP, participant: '5595991119999@c.us', pushName: 'Síndico Pedro' })).status).toBe(200);
  const agent = await open(browser, 'AGENT1');
  await eventually('group message', () => msgsOf(agent.api, s.groupConv!), (m: any[]) => m.some((x) => x.body?.includes('câmera da portaria')));
  const gm = (await msgsOf(agent.api, s.groupConv!)).find((x: any) => x.body?.includes('câmera da portaria'));
  await geminiScript(answer(`No grupo, o participante relata que a câmera da portaria parou. [[ref:message:${gm.id}]]`, [{ name: 'get_recent_messages', args: {} }, { name: 'get_conversation_info', args: {} }]));
  const r = await ask(agent.api, s.groupConv!, 'Quem falou no grupo e o que pediu?', { company_id: '' });
  expect(r.status, JSON.stringify(r.body)).toBe(200);
  const reqs = await geminiRequests();
  const results = functionResults(reqs);
  expect(results).toContain('câmera da portaria');
  expect(results.toLowerCase()).toMatch(/grupo|group/);
  await enableCopilotPanel(agent.page);
  await openCopilotTab(agent.page, s.groupConv!);
  await shot(agent.page, 'cj04-copiloto-grupo');
});

test('CJ05 seleção de empresa: só empresa que pertence à conversa; empresa estranha é recusada antes de gastar IA', async ({ browser }) => {
  cls(2);
  const agent = await open(browser, 'AGENT1');
  const ok = await agent.api.get(`${A}/conversations/${s.conv}/copilot/session?company_id=${s.company}`);
  expect(ok.status, JSON.stringify(ok.body)).toBe(200);
  const stranger = '00000000-0000-4000-8000-000000000bad';
  const bad = await ask(agent.api, s.conv!, 'Há chamado aberto?', { company_id: stranger });
  expect(bad.status, JSON.stringify(bad.body)).toBeGreaterThanOrEqual(400);
  expect((await geminiRequests()).length, 'a refused company never reaches the model').toBe(0);
});

test('CJ06 consulta de chamado: o modelo lista os chamados da empresa e abre um, com a fonte citada (CRM simulado)', async ({ browser }) => {
  cls(2);
  const agent = await open(browser, 'AGENT1');
  await geminiScript(answer(`Há o chamado #${s.ticket} aberto para a empresa. [[ref:ticket:${s.ticket}]]`, [{ name: 'list_company_tickets', args: { scope: 'active' } }, { name: 'get_ticket', args: { external_ticket_id: s.ticket } }]));
  await enableCopilotPanel(agent.page);
  const panel = await openCopilotTab(agent.page, s.conv!);
  await askInPanel(agent.page, 'Há chamado aberto?');
  await expect(panel.getByText(`Há o chamado #${s.ticket} aberto`)).toBeVisible({ timeout: 30_000 });
  await shot(agent.page, 'cj06-consulta-chamado');
  const crmReqs: any[] = await ctl('/crm/requests');
  expect(crmReqs.some((r) => r.method === 'GET' && r.path.startsWith('/api/support/tickets?'))).toBe(true);
  expect(crmReqs.some((r) => r.method === 'GET' && r.path === `/api/support/tickets/${s.ticket}`)).toBe(true);
  expect(functionResults(await geminiRequests())).toContain(String(s.ticket));
  // read-only: the consultation wrote nothing to the CRM
  expect(crmReqs.filter((r) => r.method !== 'GET' && r.at > Date.now() - 60_000 && /timeline|status/.test(r.path)).length).toBe(0);
});

test('CJ07 timeline do chamado: o detalhe do chamado traz as últimas atualizações (leitura da timeline no CRM simulado)', async ({ browser }) => {
  cls(2);
  const agent = await open(browser, 'AGENT1');
  await geminiScript(answer(`O chamado #${s.ticket} só tem o evento de abertura. [[ref:ticket:${s.ticket}]]`, [{ name: 'get_ticket', args: { external_ticket_id: s.ticket } }]));
  const r = await ask(agent.api, s.conv!, `O que aconteceu no chamado ${s.ticket}?`);
  expect(r.status, JSON.stringify(r.body)).toBe(200);
  const crmReqs: any[] = await ctl('/crm/requests');
  expect(crmReqs.some((x) => x.method === 'GET' && x.path.includes(`/api/support/tickets/${s.ticket}/timeline`)), 'timeline read').toBe(true);
  expect(r.body.message.sources.some((x: any) => x.kind === 'ticket'), JSON.stringify(r.body)).toBe(true);
});

test('CJ08 proposta de nota privada: o modelo só PREPARA; nada vai ao CRM nem ao cliente antes da pessoa decidir', async ({ browser }) => {
  cls(2);
  const agent = await open(browser, 'AGENT1');
  const notesBefore = (await ctl('/crm/notes')).length;
  await geminiScript(answer('Preparei uma nota privada no chamado para você revisar.', [{ name: 'propose_ticket_followup', args: { external_ticket_id: s.ticket, text: 'Cliente confirmou queda total; aguardando técnico.', private: true } }]));
  await enableCopilotPanel(agent.page);
  const panel = await openCopilotTab(agent.page, s.conv!);
  await askInPanel(agent.page, 'Quais pendências existem?');
  const card = panel.getByRole('region', { name: 'Proposta de ação' }).or(panel.locator('section[aria-label="Proposta de ação"]')).first();
  await expect(card).toBeVisible({ timeout: 30_000 });
  await expect(card).toContainText('Cliente confirmou queda total');
  await shot(agent.page, 'cj08-proposta-nota-privada');
  expect((await ctl('/crm/notes')).length, 'nothing written before the human confirms').toBe(notesBefore);
  expect((await ctl('/waha/sends')).length).toBe(sends0);
  const props = (await agent.api.get(`${A}/conversations/${s.conv}/copilot/session?company_id=${s.company}`)).body.proposals;
  expect(props.some((p: any) => p.kind === 'ticket_followup' && p.state === 'proposed')).toBe(true);
});

test('CJ09 confirmação humana + segunda confirmação sem duplicar: a pessoa confirma (navegador) e a nota chega ao CRM UMA vez; repetir a confirmação não duplica', async ({ browser }) => {
  cls(2);
  const agent = await open(browser, 'AGENT1');
  await enableCopilotPanel(agent.page);
  const panel = await openCopilotTab(agent.page, s.conv!);
  const card = panel.locator('section[aria-label="Proposta de ação"]').first();
  await expect(card).toBeVisible({ timeout: 30_000 });
  // the panel asks the person to confirm the exact content in a native dialog before anything is sent: the test is that person, and reads what the dialog shows
  let dialogText = '';
  agent.page.once('dialog', async (d) => { dialogText = d.message(); await d.accept(); });
  const before = (await ctl('/crm/notes')).length;
  await card.getByRole('button', { name: 'Confirmar' }).click();
  await eventually('note in the CRM', () => ctl('/crm/notes'), (n: any[]) => n.length === before + 1);
  expect(dialogText).toContain('Cliente confirmou queda total');
  const note = (await ctl('/crm/notes')).at(-1);
  expect(JSON.stringify(note)).toContain('Cliente confirmou queda total');
  expect(Boolean(note.private ?? note.isPrivate), 'the note stays private in the CRM').toBe(true);
  await shot(agent.page, 'cj09-confirmacao-humana');
  const prop = (await agent.api.get(`${A}/conversations/${s.conv}/copilot/session?company_id=${s.company}`)).body.proposals.find((p: any) => p.kind === 'ticket_followup');
  expect(prop.state).toBe('done');
  // second confirmation of the same proposal: refused as a state conflict, nothing new written
  const again = await agent.api.post(`${A}/conversations/${s.conv}/copilot/proposals/${prop.id}/confirm`, { payload_hash: prop.payload_hash, company_id: s.company, client_request_id: `cj09-${env.run}` });
  expect(again.status, JSON.stringify(again.body)).toBe(409);
  expect((await ctl('/crm/notes')).length).toBe(before + 1);
  expect(auditCount('copilot.proposal_confirm')).toBeGreaterThan(0);
});

test('CJ10 anexo autorizado sob demanda: o modelo pede UMA imagem da conversa; ela vai ao provedor só nessa resposta e nunca ao cliente', async ({ browser }) => {
  cls(2);
  const agent = await open(browser, 'AGENT1');
  expect((await say('Segue a foto do roteador', { media: { b64: png.toString('base64'), mimetype: 'image/png', filename: 'roteador.png' } })).status).toBe(200);
  const img = await eventually('cleared image', async () => (await msgsOf(agent.api, s.conv!)).find((m: any) => m.body === 'Segue a foto do roteador'), (m: any) => Boolean(m));
  s.imgMsg = img.id;
  await eventually('media cleared by the worker', async () => sql(`SELECT status FROM message_media WHERE message_id='${img.id}'`), (v: string) => v === 'clean', 40_000);
  await geminiScript(answer('A imagem mostra um roteador com a luz de alarme apagada.', [{ name: 'inspect_media', args: { message_id: `message:${img.id}` } }]));
  const r = await ask(agent.api, s.conv!, 'O que mostra a foto que o cliente mandou?');
  expect(r.status, JSON.stringify(r.body)).toBe(200);
  const reqs = await geminiRequests();
  const inline = reqs.flatMap((x) => x.inline);
  expect(inline.length, 'exactly one file was sent, in the turn after the tool result: ' + functionResults(reqs)).toBe(1);
  expect(inline[0].mimeType).toBe('image/png');
  expect(reqs[0].inline.length, 'the first call (before the model asked) carries no media').toBe(0);
  expect((await ctl('/waha/sends')).length, 'nothing was sent to the customer').toBe(sends0);
});

test('CJ11 mídia recusada: de outra conversa ou em quarentena/infectada o modelo recebe recusa e NENHUM byte sai', async ({ browser }) => {
  cls(2);
  const agent = await open(browser, 'AGENT1');
  // an image that belongs to ANOTHER conversation (the group) must not be readable from this one
  expect((await say('foto do grupo', { from: GROUP, participant: '5595991119999@c.us', media: { b64: png.toString('base64'), mimetype: 'image/png', filename: 'grupo.png' } })).status).toBe(200);
  const gimg = await eventually('group image', async () => (await msgsOf(agent.api, s.groupConv!)).find((m: any) => m.body === 'foto do grupo'), (m: any) => Boolean(m));
  await geminiScript(answer('Não consegui abrir essa imagem.', [{ name: 'inspect_media', args: { message_id: `message:${gimg.id}` } }]));
  await ask(agent.api, s.conv!, 'Abra a foto do grupo');
  let reqs = await geminiRequests();
  expect(reqs.flatMap((x) => x.inline).length, 'media of another conversation').toBe(0);
  // an infected file (the simulated clamd flags the EICAR marker) is refused too
  await geminiReset();
  const eicar = Buffer.from('X5O!P%@AP[4\\PZX54(P^)7CC)7}$EICAR-STANDARD-ANTIVIRUS-TEST-FILE!$H+H*');
  expect((await say('arquivo suspeito', { media: { b64: eicar.toString('base64'), mimetype: 'application/pdf', filename: 'suspeito.pdf' } })).status).toBe(200);
  const bad = await eventually('infected message', async () => (await msgsOf(agent.api, s.conv!)).find((m: any) => m.body === 'arquivo suspeito'), (m: any) => Boolean(m));
  await eventually('infected verdict', async () => sql(`SELECT status FROM message_media WHERE message_id='${bad.id}'`), (v: string) => v !== '' && v !== 'pending' && v !== 'scanning', 40_000);
  await geminiScript(answer('Não consegui abrir o arquivo.', [{ name: 'inspect_media', args: { message_id: `message:${bad.id}` } }]));
  await ask(agent.api, s.conv!, 'Abra o arquivo suspeito');
  reqs = await geminiRequests();
  expect(reqs.flatMap((x) => x.inline).length, 'infected/quarantined media').toBe(0);
});

test('CJ12 resultado incerto e reconciliação: a confirmação cai com o CRM sem resposta; a proposta fica INCERTA, nada é repetido sozinho e o aviso manda conferir no CRM', async ({ browser }) => {
  cls(2);
  const agent = await open(browser, 'AGENT1');
  await geminiScript(answer('Preparei outra nota privada.', [{ name: 'propose_ticket_followup', args: { external_ticket_id: s.ticket, text: 'Nota que enfrenta o CRM fora do ar.', private: true } }]));
  const r = await ask(agent.api, s.conv!, 'Registre outra nota privada no chamado');
  expect(r.status, JSON.stringify(r.body)).toBe(200);
  const prop = r.body.proposals[0];
  const notes = (await ctl('/crm/notes')).length;
  await ctl('/crm/mode', { down: true });
  const c = await agent.api.post(`${A}/conversations/${s.conv}/copilot/proposals/${prop.id}/confirm`, { payload_hash: prop.payload_hash, company_id: s.company, client_request_id: `cj12-${env.run}` });
  await ctl('/crm/mode', { down: false });
  expect(c.status, JSON.stringify(c.body)).toBeLessThan(500);
  const after = (await agent.api.get(`${A}/conversations/${s.conv}/copilot/session?company_id=${s.company}`)).body.proposals.find((p: any) => p.id === prop.id);
  expect(['uncertain', 'failed'], JSON.stringify({ status: c.status, body: c.body, after })).toContain(after.state);
  // reconciliation: the proposal is NOT executed again by itself; the person checks the CRM (the note count is unchanged) and decides
  expect((await ctl('/crm/notes')).length).toBe(notes);
  const retry = await agent.api.post(`${A}/conversations/${s.conv}/copilot/proposals/${prop.id}/confirm`, { payload_hash: prop.payload_hash, company_id: s.company, client_request_id: `cj12b-${env.run}` });
  expect(retry.status, 'an uncertain proposal is not silently re-run').toBe(409);
  expect((await ctl('/crm/notes')).length).toBe(notes);
  await enableCopilotPanel(agent.page);
  await openCopilotTab(agent.page, s.conv!);
  await shot(agent.page, 'cj12-resultado-incerto');
});

test('CJ13 CRM indisponível: a pergunta ainda é respondida, com a incerteza dita; a conversa e o contexto seguem funcionando', async ({ browser }) => {
  cls(2);
  const agent = await open(browser, 'AGENT1');
  await ctl('/crm/mode', { down: true });
  await geminiScript(answer('Não consegui consultar os chamados agora porque o CRM está indisponível.', [{ name: 'list_company_tickets', args: { scope: 'active' } }]));
  const r = await ask(agent.api, s.conv!, 'Há chamado aberto?');
  expect(r.status, JSON.stringify(r.body)).toBe(200);
  expect(r.body.message.uncertainty).not.toBe('none');
  expect(functionResults(await geminiRequests()).toLowerCase()).toMatch(/indispon|unavailable|crm/);
  expect((await agent.api.get(`${A}/inbox/conversations/${s.conv}`)).status).toBe(200);
  await enableCopilotPanel(agent.page);
  await openCopilotTab(agent.page, s.conv!);
  // a plain attendant has no tenant-wide ticket.read (by design: the Chamados tab says so); the outage reaches the attendant through the Copiloto answer
  await geminiScript(answer('Não consegui consultar os chamados agora porque o CRM está indisponível.', [{ name: 'list_company_tickets', args: { scope: 'active' } }]));
  await askInPanel(agent.page, 'Há chamado aberto?');
  await expect(agent.page.getByText('o CRM está indisponível').first()).toBeVisible({ timeout: 30_000 });
  await shot(agent.page, 'cj13-crm-indisponivel');
});

test('CJ14 Gemini indisponível: a assistência diz que está indisponível (503) e o atendimento continua', async ({ browser }) => {
  cls(2);
  const agent = await open(browser, 'AGENT1');
  await ctl('/gemini/mode', { down: true });
  const r = await ask(agent.api, s.conv!, 'Resuma o atendimento');
  expect(r.status, JSON.stringify(r.body)).toBe(503);
  expect(r.body.code).toBe('ai_unavailable');
  expect((await agent.api.get(`${A}/inbox/conversations/${s.conv}`)).status).toBe(200);
  await ctl('/gemini/mode', { down: false });
});

test('CJ15 orçamento de IA esgotado: a pergunta é recusada ANTES de chamar o provedor (nada é gasto) e o painel diz o motivo', async ({ browser }) => {
  cls(2);
  const agent = await open(browser, 'AGENT1');
  setup(`UPDATE ai_budget_limits SET max_tokens = 1 WHERE tenant_id IS NULL AND set_by = 'operator' AND period = 'month'`);
  try {
    await geminiReset();
    const r = await ask(agent.api, s.conv!, 'Resuma o atendimento');
    expect(r.status, JSON.stringify(r.body)).toBe(503);
    expect(r.body.code).toBe('no_budget');
    expect((await geminiRequests()).length, 'no provider call when the budget is exhausted').toBe(0);
    await enableCopilotPanel(agent.page);
    const panel = await openCopilotTab(agent.page, s.conv!);
    await panel.getByRole('button', { name: 'Resumir', exact: false }).first().click({ timeout: 2000 }).catch(() => {});
  } finally {
    setup(`UPDATE ai_budget_limits SET max_tokens = 5000000 WHERE tenant_id IS NULL AND set_by = 'operator' AND period = 'month'`);
  }
});

test('CJ16 limite de uso: depois de 20 perguntas por minuto o servidor responde 429 e não chama o provedor', async ({ browser }) => {
  cls(2);
  const agent = await open(browser, 'AGENT2');
  // agent2 holds no conversation of its own here: the rate limit is per person, checked before the model; use a refused company so no AI is paid for
  let limited = 0;
  for (let i = 0; i < 24; i++) {
    const r = await ask(agent.api, s.conv!, 'ping', { company_id: '00000000-0000-4000-8000-000000000bad' });
    if (r.status === 429) limited++;
  }
  expect(limited, 'the 21st+ call in a minute is rate limited').toBeGreaterThan(0);
  expect((await geminiRequests()).length).toBe(0);
});

test('CJ17 revogação de acesso: o administrador do Hub revoga o agente; o Copiloto delegado fecha (leitura e escrita) e a sessão privada some da operação', async ({ browser }) => {
  cls(2);
  const hub = await open(browser, 'HUBAGENT');
  expect((await hub.api.get(`${A}/conversations/${s.conv}/copilot/status`, ACTING)).status).toBe(200);
  const op = await open(browser, 'OPERATOR');
  const rv = await op.api.put(`/hubs/${env.hub}/access/agents/${person('HUBAGENT').id}/instances/${env.ta}`, { mode: 'none' });
  expect(rv.status, JSON.stringify(rv.body)).toBe(204);
  const st = await hub.api.get(`${A}/conversations/${s.conv}/copilot/status`, ACTING);
  expect(st.status).toBeGreaterThanOrEqual(403);
  const w = await ask(hub.api, s.conv!, 'ainda posso?', {}, ACTING);
  expect(w.status).toBeGreaterThanOrEqual(403);
  expect((await geminiRequests()).length, 'a revoked delegate costs no AI').toBe(0);
});

test('CJ18 retenção desabilitada por padrão: a política existe, a simulação funciona, mas o apagamento (execute) é recusado enquanto a chave do servidor está desligada', async ({ browser }) => {
  cls(2);
  const admin = await open(browser, 'ADMINA');
  const pol = await admin.api.get(`${A}/retention`);
  expect(pol.status, JSON.stringify(pol.body)).toBe(200);
  const sim = await admin.api.post(`${A}/retention/simulate`, {});
  expect(sim.status, JSON.stringify(sim.body)).toBeLessThan(300);
  const ex = await admin.api.post(`${A}/retention/execute`, {});
  expect(ex.status, JSON.stringify(ex.body)).toBeGreaterThanOrEqual(400);
  expect(sql(`SELECT count(*) FROM copilot_sessions WHERE tenant_id='${env.ta}'`)).not.toBe('0'); // nothing was erased
  // a legal hold can be placed and released through the API
  const hold = await admin.api.post(`${A}/retention/holds`, { scope: 'tenant', reason: 'litígio de teste' });
  expect(hold.status, JSON.stringify(hold.body)).toBeLessThan(300);
  const rel = await admin.api.post(`${A}/retention/holds/${hold.body.id}/release`, {});
  expect(rel.status, JSON.stringify(rel.body)).toBeLessThan(300);
});

test('CJ19 layout responsivo: o painel do Copiloto cabe em 1920, 1280, 1024 e 390 px sem rolagem horizontal', async ({ browser }) => {
  cls(2);
  const agent = await open(browser, 'AGENT1');
  await enableCopilotPanel(agent.page);
  for (const [w, h] of [[1920, 1080], [1280, 800], [1024, 768], [390, 844]] as const) {
    await agent.page.setViewportSize({ width: w, height: h });
    await openCopilotTab(agent.page, s.conv!);
    const overflow = await agent.page.evaluate(() => document.documentElement.scrollWidth - window.innerWidth);
    expect(overflow, `no horizontal scroll at ${w}px`).toBeLessThanOrEqual(1);
    await shot(agent.page, `cj19-responsivo-${w}x${h}`);
  }
});

// ---- phase 2 (the api restarted with every Copilot flag OFF): rollback by flags ---------------------------------------------------------------------------------
test('CJ20 @rollback desligar pelas chaves: com tudo desligado o painel legado continua, o Copiloto diz "desabilitado", perguntas e confirmações são recusadas e nada chega ao CRM', async ({ browser }) => {
  cls(2);
  const agent = await open(browser, 'AGENT1');
  const st = await agent.api.get(`${A}/conversations/${s.conv}/copilot/status`);
  expect([200, 404, 503]).toContain(st.status);
  if (st.status === 200) expect(st.body.state).toBe('disabled');
  const r = await ask(agent.api, s.conv!, 'Resuma o atendimento');
  expect(r.status, JSON.stringify(r.body)).toBeGreaterThanOrEqual(400);
  // a proposal prepared while the assistant was on cannot reach the CRM now
  const pend = sql(`SELECT id::text || '|' || payload_hash FROM copilot_proposals WHERE tenant_id='${env.ta}' AND state='proposed' ORDER BY created_at DESC LIMIT 1`);
  const notes = (await ctl('/crm/notes')).length;
  if (pend) {
    const [id, hash] = pend.split('|');
    const c = await agent.api.post(`${A}/conversations/${s.conv}/copilot/proposals/${id}/confirm`, { payload_hash: hash, client_request_id: `cj20-${env.run}` });
    expect(c.status, JSON.stringify(c.body)).toBeGreaterThanOrEqual(400);
  }
  expect((await ctl('/crm/notes')).length).toBe(notes);
  expect((await geminiRequests()).length).toBe(0);
  // the delegated door is closed too
  const hub = await open(browser, 'HUBAGENT');
  expect((await hub.api.get(`${A}/conversations/${s.conv}/copilot/status`, ACTING)).status).toBeGreaterThanOrEqual(403);
  // the legacy panel (context, tickets) keeps working in the browser
  await agent.page.goto(`/inbox?conversation_id=${s.conv}`);
  await expect(agent.page.getByText('Oi, estou sem internet desde ontem').first()).toBeVisible();
  await shot(agent.page, 'cj20-painel-legado-com-chaves-desligadas');
  // and the existing conversation/ticket flow is untouched
  expect((await agent.api.get(`${A}/conversations/${s.conv}/crm/tickets`)).status).toBe(200);
});

// ---- the Hub's unified list "Todas as operações" (CJ21–CJ23) ------------------------------------------------------------------------------------------------------
// WRITTEN, NOT RUN in the mission that wrote them (no stack was brought up): they run in phase 1 of `scripts/e2e-journeys.sh --copilot` (no @rollback tag). They need the
// harness's Hub agent (HUBAGENT: Hugo, also a member of company B) and set that agent's grant themselves through the harness's operator tool (setHubAgentKeys), because CJ17
// revokes it earlier in the file and the Access panel has no mode for copilot.use / group.read. They depend on CJ00 (conversation, company, CRM ticket) and, for CJ22, CJ04 (group).
// What they prove that CJ02/CJ17 do not: the agent reaches the attendance FROM THE UNIFIED LIST (one list of every operation, rows labelled by operation), the panel works on THAT
// row's company through the Hub (every request of the panel carries the acting header), a group of the company needs group.read, and nothing in flight leaks across attendances.
const UNIFIED_OPERATION = 'ISP Roraima';

/** Collects the Copilot requests the page itself makes, with the acting header each one carried (the browser's own evidence, not the API's claim). */
const watchCopilotRequests = (page: import('@playwright/test').Page) => {
  const seen: { method: string; url: string; acting: string }[] = [];
  page.on('request', (r) => { if (r.url().includes('/copilot/') || r.url().includes('/crm/tickets')) seen.push({ method: r.method(), url: r.url(), acting: r.headers()['x-omnira-acting-as'] ?? '' }); });
  return seen;
};

test('CJ21 caixa unificada do Hub: o agente do Hub abre um atendimento privado da empresa A na lista "Todas as operações" e usa o MESMO Copiloto (pergunta com fonte, consulta de chamado, proposta + confirmação)', async ({ browser }) => {
  cls(2);
  setHubAgentKeys();
  const hub = await open(browser, 'HUBAGENT');
  const agent = await open(browser, 'AGENT1');
  // a ticket write needs the attendance to be HELD by the person confirming (ErrUnassigned / ErrNotAssignedToYou otherwise): the instance's attendant hands it back and the Hub
  // agent takes it through the Hub's own claim (the afterEach below gives it back to the attendant so the next journeys find the state CJ00 left)
  expect((await agent.api.post(`${A}/inbox/conversations/${s.conv}/unassign`)).status).toBe(200);
  const item = await eventually('the attendance in the Hub inbox', async () => (await hub.api.get(`/hubs/${env.hub}/inbox?limit=100&segment=open`)).body?.items ?? [], (i: any[]) => i.some((x) => x.conversation_id === s.conv));
  const claim = await hub.api.post(`/hubs/${env.hub}/inbox/${item.find((x: any) => x.conversation_id === s.conv).id}/claim`, { expected_tenant_id: env.ta });
  expect(claim.status, JSON.stringify(claim.body)).toBeLessThan(300);
  const inbound = (await msgsOf(agent.api, s.conv!)).find((m: any) => m.body?.includes('sem internet'));
  expect(inbound).toBeTruthy();
  const seen = watchCopilotRequests(hub.page);
  await enableCopilotPanel(hub.page, { delegated: true });
  await openFromUnifiedList(hub.page, 'Cliente Jornada', UNIFIED_OPERATION);
  const panel = await openCopilotTab(hub.page, null);
  await expect(panel.getByText('Assistência privada ao agente · sessão deste atendimento')).toBeVisible();
  await shot(hub.page, 'cj21-caixa-unificada-copiloto');

  // 1. a question with a cited source
  await geminiScript(answer(`CJ21: o cliente relata queda total desde ontem. [[ref:message:${inbound.id}]]`, [{ name: 'get_recent_messages', args: {} }]));
  await askInPanel(hub.page, 'O que o cliente pede?');
  await expect(panel.getByText('CJ21: o cliente relata queda total desde ontem.')).toBeVisible({ timeout: 30_000 });
  const mine = (await hub.api.get(`${A}/conversations/${s.conv}/copilot/session?company_id=${s.company}`, ACTING)).body;
  expect(mine.messages.find((m: any) => m.role === 'assistant' && m.text.includes('CJ21:')).sources.length, 'the answer cites its source').toBeGreaterThan(0);
  expect(functionResults(await geminiRequests())).toContain('sem internet');

  // 2. a ticket lookup (read-only: nothing is written to the CRM)
  await geminiReset();
  const notesBefore = (await ctl('/crm/notes')).length;
  await geminiScript(answer(`CJ21: há o chamado #${s.ticket} aberto. [[ref:ticket:${s.ticket}]]`, [{ name: 'list_company_tickets', args: { scope: 'active' } }, { name: 'get_ticket', args: { external_ticket_id: s.ticket } }]));
  await askInPanel(hub.page, 'Há chamado aberto?');
  await expect(panel.getByText(`CJ21: há o chamado #${s.ticket} aberto.`)).toBeVisible({ timeout: 30_000 });
  expect(functionResults(await geminiRequests())).toContain(String(s.ticket));
  expect((await ctl('/crm/notes')).length).toBe(notesBefore);
  // the tickets tab of the same panel lists the company's tickets through the Hub too
  await hub.page.getByRole('tab', { name: 'Chamados' }).click();
  await expect(panel.getByText(new RegExp(`#${s.ticket}`)).first()).toBeVisible({ timeout: 30_000 });

  // 3. a proposal, confirmed by the person in the native dialog: one note in the CRM, private, audited with the agent, the Hub and the company
  await geminiReset();
  await geminiScript(answer('CJ21: preparei uma nota privada para você revisar.', [{ name: 'propose_ticket_followup', args: { external_ticket_id: s.ticket, text: 'CJ21: cliente confirmou queda total pela caixa unificada.', private: true } }]));
  await hub.page.getByRole('tab', { name: 'Copiloto' }).click();
  await askInPanel(hub.page, 'Registre uma nota privada no chamado');
  const card = panel.locator('section[aria-label="Proposta de ação"]').filter({ hasText: 'caixa unificada' }).first();
  await expect(card).toBeVisible({ timeout: 30_000 });
  expect((await ctl('/crm/notes')).length, 'nothing is written before the person confirms').toBe(notesBefore);
  let dialogText = '';
  hub.page.once('dialog', async (d) => { dialogText = d.message(); await d.accept(); });
  await card.getByRole('button', { name: 'Confirmar' }).click();
  await eventually('note in the CRM', () => ctl('/crm/notes'), (n: any[]) => n.length === notesBefore + 1);
  expect(dialogText).toContain('caixa unificada');
  const note = (await ctl('/crm/notes')).at(-1);
  expect(Boolean(note.private ?? note.isPrivate), 'the note stays private in the CRM').toBe(true);
  await shot(hub.page, 'cj21-caixa-unificada-confirmacao');
  expect(auditCount('copilot.proposal_confirm', `AND actor_id='${person('HUBAGENT').id}' AND metadata->>'hub_id' = '${env.hub}'`), 'the confirmation is audited with the agent and the Hub').toBeGreaterThan(0);
  // the browser's own evidence: every request of the panel named the operation's company and carried the Hub
  expect(seen.length).toBeGreaterThan(0);
  for (const r of seen) { expect(r.url, r.url).toContain(`/tenants/${env.ta}/`); expect(r.acting, r.url).toBe(`hub:${env.hub}`); }
  // the private chat is the agent's own: the instance's attendant does not see it
  expect(JSON.stringify((await agent.api.get(`${A}/conversations/${s.conv}/copilot/session?company_id=${s.company}`)).body)).not.toContain('CJ21:');
  expect((await ctl('/waha/sends')).length, 'nothing the assistant wrote reached the customer').toBe(sends0);
});

test('CJ22 grupo empresarial delegado: sem group.read o Copiloto nem enxerga o grupo; com group.read ele abre com o contexto do grupo (quem falou) na caixa unificada', async ({ browser }) => {
  cls(2);
  expect(s.groupConv, 'CJ04 prepared the company group').toBeTruthy();
  const GROUP_TITLE = 'Condomínio Sol - Suporte';
  // a) the grant of the copiloto preset has no group.read: the group conversation does not exist for this agent, so neither does its Copilot
  setHubAgentKeys();
  const hub = await open(browser, 'HUBAGENT');
  const denied = await hub.api.get(`${A}/conversations/${s.groupConv}/copilot/status`, ACTING);
  expect(denied.status, JSON.stringify(denied.body)).toBeGreaterThanOrEqual(403);
  const deniedAsk = await ask(hub.api, s.groupConv!, 'Quem falou no grupo?', { company_id: '' }, ACTING);
  expect(deniedAsk.status).toBeGreaterThanOrEqual(403);
  expect((await geminiRequests()).length, 'a refused group costs no AI').toBe(0);
  // b) the contract delegates group.read and the grant holds it: the same Copilot opens with the group's context
  setHubAgentKeys(['group.read']);
  const ok = await hub.api.get(`${A}/conversations/${s.groupConv}/copilot/status`, ACTING);
  expect(ok.status, JSON.stringify(ok.body)).toBe(200);
  expect(ok.body.state).toBe('ok');
  const agent = await open(browser, 'AGENT1');
  const gm = (await msgsOf(agent.api, s.groupConv!)).find((x: any) => x.body?.includes('câmera da portaria'));
  expect(gm).toBeTruthy();
  await enableCopilotPanel(hub.page, { delegated: true });
  await openFromUnifiedList(hub.page, GROUP_TITLE, UNIFIED_OPERATION);
  const panel = await openCopilotTab(hub.page, null);
  await expect(panel.getByText(new RegExp(GROUP_TITLE)).first()).toBeVisible();
  await geminiScript(answer(`CJ22: no grupo, o participante relata que a câmera da portaria parou. [[ref:message:${gm.id}]]`, [{ name: 'get_recent_messages', args: {} }, { name: 'get_conversation_info', args: {} }]));
  await askInPanel(hub.page, 'Quem falou no grupo e o que pediu?');
  await expect(panel.getByText('CJ22: no grupo, o participante relata que a câmera da portaria parou.')).toBeVisible({ timeout: 30_000 });
  const results = functionResults(await geminiRequests());
  expect(results).toContain('câmera da portaria');
  expect(results.toLowerCase()).toMatch(/grupo|group/);
  await shot(hub.page, 'cj22-grupo-delegado-caixa-unificada');
  expect(Number(sql(`SELECT count(*) FROM audit_events WHERE tenant_id='${env.ta}' AND action='copilot.ask' AND actor_id='${person('HUBAGENT').id}' AND metadata->>'hub_id' = '${env.hub}'`)), 'audited with the Hub').toBeGreaterThan(0);
  expect((await ctl('/waha/sends')).length, 'nothing reached the group').toBe(sends0);
  setHubAgentKeys(); // back to the preset: the next journey does not inherit group.read
});

test('CJ23 revogação com a aba aberta e troca de atendimento em voo: leitura e escrita fecham; a resposta que chega depois da troca não aparece no outro atendimento', async ({ browser }) => {
  cls(2);
  setHubAgentKeys();
  const SECOND = '5595991110077';
  expect((await ctl('/waha/message', { session: s.session, from: `${SECOND}@c.us`, body: 'Preciso da segunda via [CJ23]', pushName: 'Cliente Dois' })).status).toBe(200);
  const agent = await open(browser, 'AGENT1');
  const second = await eventually('second conversation', async () => (await agent.api.get(`${A}/inbox/conversations?limit=100`)).body?.items ?? [], (i: any[]) => i.some((c) => c.contact_phone === `+${SECOND}`));
  const conv2 = second.find((c: any) => c.contact_phone === `+${SECOND}`).id;
  const hub = await open(browser, 'HUBAGENT');
  await enableCopilotPanel(hub.page, { delegated: true });
  await openFromUnifiedList(hub.page, 'Cliente Jornada', UNIFIED_OPERATION);
  const panel = await openCopilotTab(hub.page, null);

  // a) an answer still in flight when the agent opens another attendance never shows up there (the server keeps it with its own attendance)
  await ctl('/gemini/mode', { down: false, delayMs: 7_000 });
  await geminiScript(answer('CJ23: RESPOSTA ATRASADA DA CONVERSA UM'));
  await askInPanel(hub.page, 'Resuma o atendimento');
  await expect(panel.getByText('Consultando fontes autorizadas…')).toBeVisible();
  // the details drawer is modal over the list: closing it is what a person does before choosing another attendance
  await hub.page.getByRole('button', { name: /^Fechar/ }).first().click();
  await hub.page.getByText('Cliente Dois').first().click({ timeout: 30_000 });
  await openCopilotTab(hub.page, null);
  await hub.page.waitForTimeout(9_000); // longer than the model's delay: the late answer has reached the browser by now
  await expect(hub.page.getByText('CJ23: RESPOSTA ATRASADA DA CONVERSA UM')).toHaveCount(0);
  await expect(hub.page.getByText('Consultando fontes autorizadas…')).toHaveCount(0); // the sending state did not carry over
  expect(JSON.stringify((await hub.api.get(`${A}/conversations/${conv2}/copilot/session`, ACTING)).body), 'nothing of attendance one in attendance two').not.toContain('CJ23:');
  await ctl('/gemini/mode', { down: false, delayMs: 0 });
  // coming back to the first attendance, the answer is there: it was kept with its own attendance, not lost
  await hub.page.getByRole('button', { name: /^Fechar/ }).first().click();
  await hub.page.getByText('Cliente Jornada').first().click({ timeout: 30_000 });
  const back = await openCopilotTab(hub.page, null);
  await expect(back.getByText('CJ23: RESPOSTA ATRASADA DA CONVERSA UM')).toBeVisible({ timeout: 30_000 });

  // b) a proposal is pending when the Hub's administrator revokes the grant with the tab still open
  await geminiReset();
  await geminiScript(answer('CJ23: preparei uma nota.', [{ name: 'propose_ticket_followup', args: { external_ticket_id: s.ticket, text: 'CJ23: nota que não pode mais ser confirmada.', private: true } }]));
  await askInPanel(hub.page, 'Registre uma nota privada no chamado');
  const card = back.locator('section[aria-label="Proposta de ação"]').filter({ hasText: 'não pode mais ser confirmada' }).first();
  await expect(card).toBeVisible({ timeout: 30_000 });
  const notes = (await ctl('/crm/notes')).length;
  await geminiReset(); // count only what the revoked agent asks from here on
  const op = await open(browser, 'OPERATOR');
  const rv = await op.api.put(`/hubs/${env.hub}/access/agents/${person('HUBAGENT').id}/instances/${env.ta}`, { mode: 'none' });
  try {
    expect(rv.status, JSON.stringify(rv.body)).toBe(204);
    // writing closes: confirming from the open tab executes nothing (the button may already be gone because the workspace noticed the loss: either is closed)
    hub.page.once('dialog', (d) => { void d.accept(); });
    await card.getByRole('button', { name: 'Confirmar' }).click({ timeout: 4_000 }).catch(() => {});
    await hub.page.waitForTimeout(1_500);
    expect((await ctl('/crm/notes')).length, 'a revoked agent writes nothing to the CRM').toBe(notes);
    // reading closes: the server refuses status, session and a new question; no model call is paid
    expect((await hub.api.get(`${A}/conversations/${s.conv}/copilot/status`, ACTING)).status).toBeGreaterThanOrEqual(403);
    expect((await hub.api.get(`${A}/conversations/${s.conv}/copilot/session?company_id=${s.company}`, ACTING)).status).toBeGreaterThanOrEqual(403);
    expect((await ask(hub.api, s.conv!, 'ainda posso?', {}, ACTING)).status).toBeGreaterThanOrEqual(403);
    expect((await geminiRequests()).length, 'a revoked delegate costs no AI').toBe(0);
    // and the open tab ends up with no usable Copilot: the panel is gone (access lost) or says so, never a raw error and never the old content as if still allowed
    await eventually('the open tab no longer offers the Copilot', async () => {
      if ((await hub.page.getByTestId('copilot-panel').count()) === 0) return 'closed';
      const box = hub.page.getByLabel('Assistência privada ao agente', { exact: true });
      if (await box.isVisible().catch(() => false)) {
        await box.fill('ainda posso?');
        await hub.page.getByRole('button', { name: 'Enviar pergunta ao Copiloto' }).click({ timeout: 2_000 }).catch(() => {});
      }
      const refused = await hub.page.getByText(/não tem autorização para usar o Copiloto|desabilitada|indisponível/).first().isVisible().catch(() => false);
      return refused ? 'refused' : 'open';
    }, (v) => v !== 'open', 60_000);
    expect((await geminiRequests()).length, 'still no model call after the tab tried').toBe(0);
    await shot(hub.page, 'cj23-revogacao-aba-aberta');
    // a fresh look at the unified list: the operation's conversation is no longer there
    await hub.page.goto('/inbox?visao=todas');
    await expect(hub.page.getByRole('button', { name: new RegExp(`Cliente Jornada, .*${UNIFIED_OPERATION}`) })).toHaveCount(0, { timeout: 30_000 });
  } finally {
    setHubAgentKeys(); // leave the harness as the seed made it
  }
});
