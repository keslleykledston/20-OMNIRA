import fs from 'node:fs';
import { test, type Browser, type BrowserContext, type Page } from '@playwright/test';
import { apiOf, ctl, env, eventually, expect, person, session, signIn, sql, T, type Api } from './support';

// The operational journeys of docs/product/PRODUCT-RECOVERY.md §8, executed against the real stack (scripts/e2e-journeys.sh).
// Each test is titled "Jnn ..." and carries its classification as the annotation "class":
//   1 = validated end to end with real components          2 = validated with a SIMULATED external provider (WAHA/CRM/clamd)
//   3 = partially validated (the title says what is missing) 4 = needs external homologation   5 = failed (with cause)
// One stack, one story: the journeys run in order (one worker) and later ones reuse what earlier ones created (the WhatsApp line, the conversation).
// NOT serial mode: a failing journey must not skip the others. Playwright restarts the worker after a failure, so the shared state lives in a file.

const A = T(env.ta);
const B = T(env.tb);
const CUSTOMER = '5595991110001';
const CUSTOMER_JID = `${CUSTOMER}@c.us`;
type Shared = { conn?: string; session?: string; conv?: string; groupConv?: string; groupId?: string };
const STATE = `${process.env.E2E_OUT ?? '/tmp'}/journeys-state.json`;
const s: Shared = new Proxy(fs.existsSync(STATE) ? JSON.parse(fs.readFileSync(STATE, 'utf8')) : {}, {
  set(target, k, v) { target[k] = v; fs.writeFileSync(STATE, JSON.stringify(target)); return true; },
});
const ctxs: BrowserContext[] = [];
const open = async (browser: Browser, who: Parameters<typeof session>[1]) => {
  const x = await session(browser, who);
  ctxs.push(x.ctx);
  return x;
};
const cls = (n: 1 | 2 | 3 | 4 | 5, note = '') => test.info().annotations.push({ type: 'class', description: `${n}${note ? ` ${note}` : ''}` });
const say = (body: string, extra: Record<string, unknown> = {}) => ctl('/waha/message', { session: s.session, from: CUSTOMER_JID, body, pushName: 'Cliente Jornada', ...extra });
const convOf = (api: Api, tenantPath: string, phone = `+${CUSTOMER}`) =>
  eventually('conversation in the inbox', async () => (await api.get(`${tenantPath}/inbox/conversations?limit=100`)).body?.items ?? [], (items: any[]) => items.some((c) => c.contact_phone === phone))
    .then((items: any[]) => items.find((c) => c.contact_phone === phone));

test.afterAll(async () => { for (const c of ctxs) await c.close().catch(() => {}); });

/** The WhatsApp line (WAHA simulated) of company A: shared by J00 and by the journeys that can also run alone (-g). */
async function prepareLine(browser: Browser) {
  if (s.conn && sql(`SELECT status FROM channel_connections WHERE id='${s.conn}'`) === 'active') return; // --keep re-run: the line already exists
  const admin = await open(browser, 'ADMINA');
  const created = await admin.api.post(`${A}/channels/waha/connections`, { risk_acknowledged: true });
  expect(created.status, JSON.stringify(created.body)).toBe(201);
  s.conn = created.body.id;
  const started = await admin.api.post(`${A}/channels/waha/connections/${s.conn}/session/start`);
  expect(started.status, JSON.stringify(started.body)).toBe(200);
  // the simulator got what real WAHA gets: the session, OMNIRA's webhook URL and an HMAC key
  const sessions = await ctl('/waha/sessions');
  const mine = sessions.find((x: any) => x.webhookUrl.includes('/webhooks/v1/whatsapp/waha/'));
  expect(mine?.hasKey).toBe(true);
  s.session = mine.name;
  expect(sql(`SELECT status FROM channel_connections WHERE id='${s.conn}'`)).toBe('active');
}

test('J00 preparação: o administrador da empresa A conecta uma linha WhatsApp (WAHA simulado) pela API real', async ({ browser }) => {
  cls(2);
  await prepareLine(browser);
});

test('J01 cliente inicia conversa privada: webhook assinado -> contato, conversa e mensagem na caixa do agente (navegador)', async ({ browser }) => {
  cls(2);
  // a forged event (wrong HMAC) is refused and writes nothing
  const forged = await say('forjada', { wrongKey: true });
  expect(forged.status).toBe(401);
  const r = await say('Oi, estou sem internet desde ontem');
  expect(r.status, r.body).toBe(200);
  const agent = await open(browser, 'AGENT1');
  const conv = await convOf(agent.api, A);
  s.conv = conv.id;
  expect(sql(`SELECT count(*) FROM messages WHERE tenant_id='${env.ta}' AND body='forjada'`)).toBe('0');
  // the agent sees it in the real web app
  await agent.page.goto(`/inbox?conversation_id=${conv.id}`);
  await expect(agent.page.getByText('Oi, estou sem internet desde ontem').first()).toBeVisible();
  await expect(agent.page.getByText(/Cliente Jornada|5595991110001/).first()).toBeVisible();
});

test('J02 agente recebe e responde: assume pela tela, responde pela tela, o worker entrega ao WAHA simulado e os acks chegam', async ({ browser }) => {
  cls(2);
  const agent = await open(browser, 'AGENT1');
  await agent.page.goto(`/inbox?conversation_id=${s.conv}`);
  await expect(agent.page.getByText('Oi, estou sem internet desde ontem').first()).toBeVisible();
  await agent.page.getByRole('button', { name: 'Assumir', exact: true }).first().click();
  await eventually('assignment', () => sql(`SELECT assigned_to_user_id FROM conversations WHERE id='${s.conv}'`), (v) => v === person('AGENT1').id);
  await agent.page.getByPlaceholder('Escreva uma resposta...').fill('Olá! Vou verificar seu acesso agora.');
  await agent.page.getByRole('button', { name: /Enviar|Send/ }).click();
  await expect(agent.page.getByText('Olá! Vou verificar seu acesso agora.').first()).toBeVisible();
  // NATS -> worker -> WAHA (simulated): exactly one send, to the customer's chat, with the text
  const sends = await eventually('the worker to deliver', () => ctl('/waha/sends'), (x: any[]) => x.some((m) => m.text === 'Olá! Vou verificar seu acesso agora.'));
  const sent = sends.filter((m: any) => m.text === 'Olá! Vou verificar seu acesso agora.');
  expect(sent).toHaveLength(1);
  expect(sent[0].chatId).toBe(CUSTOMER_JID);
  const msgId = await eventually('message sent', () => sql(`SELECT id||'|'||status||'|'||coalesce(provider_message_id,'') FROM messages WHERE conversation_id='${s.conv}' AND body='Olá! Vou verificar seu acesso agora.'`), (v) => v.split('|')[1] === 'sent');
  const providerId = msgId.split('|')[2];
  expect(providerId).toBe(sent[0].id);
  for (const ack of ['DEVICE', 'READ']) expect((await ctl('/waha/ack', { session: s.session, messageId: providerId, ackName: ack })).status).toBe(200);
  await eventually('read status', () => sql(`SELECT status FROM messages WHERE provider_message_id='${providerId}'`), (v) => v === 'read');
});

const GROUP = '120363000000000001@g.us';
const GROUP2 = '120363000000000002@g.us';
const SINDICO = '5595991110002@c.us';
const groupSay = (from: string, body: string, extra: Record<string, unknown> = {}) => ctl('/waha/message', { session: s.session, from, participant: SINDICO, pushName: 'Síndico Paulo', body, ...extra });
/** The person holds the conversation (assign is idempotent for the holder; anything else must already be theirs). */
const hold = async (api: Api, conv: string, who: Parameters<typeof person>[0]) => {
  await api.post(`${A}/inbox/conversations/${conv}/assign`);
  expect(sql(`SELECT coalesce(assigned_to_user_id::text,'') FROM conversations WHERE id='${conv}'`)).toBe(person(who).id);
};
const msgs = async (api: Api, conv: string) => (await api.get(`${A}/inbox/conversations/${conv}/messages?limit=100`)).body?.items ?? [];

test('J03 cliente escreve em grupo: grupo habilitado, atendimento aberto, mensagem do participante entra na conversa do grupo (navegador)', async ({ browser }) => {
  cls(2);
  await ctl('/waha/groups', { session: s.session, groups: [{ id: GROUP, subject: 'Condomínio Sol - Suporte' }, { id: GROUP2, subject: 'Loja Centro - TI' }] });
  const admin = await open(browser, 'ADMINA');
  const en = await admin.api.post(`${A}/groups`, { provider_group_id: GROUP });
  expect([200, 201], JSON.stringify(en.body)).toContain(en.status);
  s.groupId = en.body.id;
  const att = await admin.api.post(`${A}/groups/${s.groupId}/attendance`, {});
  expect([200, 201], JSON.stringify(att.body)).toContain(att.status);
  s.groupConv = att.body.conversation_id;
  const r = await groupSay(GROUP, 'Bom dia, a câmera da portaria parou');
  expect(r.status, r.body).toBe(200);
  const agent = await open(browser, 'AGENT1');
  await eventually('group message in the conversation', () => msgs(agent.api, s.groupConv!), (m: any[]) => m.some((x) => x.body === 'Bom dia, a câmera da portaria parou'));
  await agent.page.goto(`/inbox?conversation_id=${s.groupConv}`);
  await expect(agent.page.getByText('Bom dia, a câmera da portaria parou').first()).toBeVisible();
  await expect(agent.page.getByText('Condomínio Sol - Suporte').first()).toBeVisible();
});

test('J04 identifica grupo, remetente e empresa: empresa vinculada ao grupo, participante identificado por mensagem', async ({ browser }) => {
  cls(2);
  const admin = await open(browser, 'ADMINA');
  const acc = await admin.api.post(`${A}/accounts`, { name: 'Condomínio Sol Ltda', account_type: 'customer' });
  expect(acc.status, JSON.stringify(acc.body)).toBe(201);
  const link = await admin.api.put(`${A}/groups/${s.groupId}/account`, { account_id: acc.body.id });
  expect(link.status, JSON.stringify(link.body)).toBeLessThan(300);
  const groups = (await admin.api.get(`${A}/groups`)).body;
  const g = (groups.items ?? groups).find((x: any) => x.id === s.groupId);
  expect(JSON.stringify(g)).toContain('Condomínio Sol Ltda');
  const parts = (await admin.api.get(`${A}/groups/${s.groupId}/participants`)).body;
  expect(JSON.stringify(parts)).toContain('Síndico Paulo');
  // the author is kept PER MESSAGE in the group's conversation
  const m = (await msgs(admin.api, s.groupConv!)).find((x: any) => x.body === 'Bom dia, a câmera da portaria parou');
  expect(JSON.stringify(m)).toMatch(/Síndico Paulo|5595991110002/);
});

test('J05 grupo pendente autorizado: com captura de pendentes ligada pela operadora, a 1ª mensagem de um grupo novo fica guardada e aparece ao habilitar', async ({ browser }) => {
  cls(2);
  const op = await open(browser, 'OPERATOR');
  const sw = await op.api.patch(`/hubs/${env.hub}/companies/${env.ta}`, { capabilities: { group_pending_capture: true } });
  expect(sw.status, JSON.stringify(sw.body)).toBeLessThan(300);
  const r = await groupSay(GROUP2, 'Primeira mensagem antes de alguém classificar o grupo');
  expect(r.status, r.body).toBe(200);
  expect(sql(`SELECT reading_state FROM wa_groups WHERE tenant_id='${env.ta}' AND provider_group_id='${GROUP2}'`)).toBe('pending');
  const admin = await open(browser, 'ADMINA');
  const en = await admin.api.post(`${A}/groups`, { provider_group_id: GROUP2 });
  expect([200, 201], JSON.stringify(en.body)).toContain(en.status);
  const hist = (await admin.api.get(`${A}/groups/${en.body.id}/messages`)).body;
  expect(JSON.stringify(hist)).toContain('Primeira mensagem antes de alguém classificar o grupo');
  const att = await admin.api.post(`${A}/groups/${en.body.id}/attendance`, {});
  expect([200, 201]).toContain(att.status);
  await eventually('backfilled history in the new conversation', () => msgs(admin.api, att.body.conversation_id), (m: any[]) => m.some((x) => x.body === 'Primeira mensagem antes de alguém classificar o grupo'));
});

test('J06 contato de duas empresas: o mesmo contato vinculado a duas empresas (sem escolha de empresa no atendimento)', async ({ browser }) => {
  cls(3, 'só o vínculo pela API; a escolha da empresa no atendimento (navegador) é a J23');
  const admin = await open(browser, 'ADMINA');
  const conv = (await admin.api.get(`${A}/inbox/conversations/${s.conv}`)).body;
  const contact = conv.contact_id;
  const ids: string[] = [];
  for (const name of ['Mercado Bom Preço', 'Padaria Central']) {
    const acc = await admin.api.post(`${A}/accounts`, { name, account_type: 'customer' });
    expect(acc.status, JSON.stringify(acc.body)).toBe(201);
    ids.push(acc.body.id);
    const l = await admin.api.post(`${A}/contacts/${contact}/accounts`, { account_id: acc.body.id, relationship_type: 'owner', primary: ids.length === 1 });
    expect(l.status, JSON.stringify(l.body)).toBe(200);
  }
  const cl = (await admin.api.get(`${A}/contacts/${contact}/classification`)).body;
  const txt = JSON.stringify(cl);
  expect(txt).toContain('Mercado Bom Preço');
  expect(txt).toContain('Padaria Central');
});

test('J07 operações no mesmo Workspace: quem é membro de B e delegado do Hub em A vê as duas operações no mesmo painel (navegador)', async ({ browser }) => {
  cls(3, 'a troca sem recarregar não é exercitada aqui (sem conversa esperando nas duas operações); só no Playwright mock de W2');
  const hub = await open(browser, 'HUBAGENT');
  const ops = (await hub.api.get('/me/operations')).body;
  const keys = ops.map((o: any) => `${o.tenant_id}:${o.acting}`);
  expect(keys).toContain(`${env.tb}:member`);
  expect(keys).toContain(`${env.ta}:hub:${env.hub}`);
  await hub.page.goto('/inbox');
  const nav = hub.page.getByRole('navigation', { name: 'Operações' });
  await expect(nav).toBeVisible();
  await expect(nav.getByText('ISP Roraima').first()).toBeVisible();
  await expect(nav.getByText('NorteNet').first()).toBeVisible();
});

const PNG = 'iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mNk+M9QDwADhgGAWjR9awAAAABJRU5ErkJggg==';
test('J08 acessa mídias: imagem recebida -> worker baixa do WAHA simulado, antivírus simulado libera, o agente baixa pela API e vê na tela', async ({ browser }) => {
  cls(2);
  const r = await say('', { media: { b64: PNG, mimetype: 'image/png', filename: 'foto-roteador.png' } });
  expect(r.status, r.body).toBe(200);
  const agent = await open(browser, 'AGENT1');
  const m = await eventually('media cleared', async () => (await msgs(agent.api, s.conv!)).find((x: any) => x.provider_message_id === r.messageId || x.media_status === 'clean' || x.media?.status === 'clean'),
    (x: any) => Boolean(x) && sql(`SELECT coalesce(max(status),'') FROM message_media WHERE message_id='${x.id}'`) === 'clean', 60_000);
  const dl = await agent.page.request.get(`/api/v1${A}/messages/${m.id}/media`);
  expect(dl.status()).toBe(200);
  expect(Buffer.from(await dl.body()).equals(Buffer.from(PNG, 'base64'))).toBe(true);
  expect((await ctl('/av')).scans).toBeGreaterThan(0);
  await agent.page.goto(`/inbox?conversation_id=${s.conv}`);
  await expect(agent.page.locator('img[src*="/media"]').first()).toBeVisible();
});

const CRM_COMPANY = { id: '7001', name: 'Mercado Bom Preço', razaoSocial: 'Mercado Bom Preço Ltda', cnpj: '11222333000181', city: 'Boa Vista', state: 'RR', isActive: true };
test('J09 consulta CRM: o administrador conecta o CRM K3G (simulado) e a lista de empresas vem do CRM', async ({ browser }) => {
  cls(2);
  await ctl('/crm/seed', { companies: [CRM_COMPANY, { ...CRM_COMPANY, id: '7002', name: 'Padaria Central', cnpj: '22333444000190' }], contacts: [{ id: 'c-1', name: 'Cliente Jornada', phone: `+${CUSTOMER}`, email: '', companyId: '7001' }] });
  const admin = await open(browser, 'ADMINA');
  const c = await admin.api.post(`${A}/channels/connections`, { provider: 'k3g_crm', inputs: { base_url: env.crm, token: env.crmToken } });
  expect(c.status, JSON.stringify(c.body)).toBe(201);
  const t = await admin.api.post(`${A}/channels/connections/${c.body.id}/test`);
  expect(t.status, JSON.stringify(t.body)).toBe(200);
  const list = await admin.api.get(`${A}/crm/companies`);
  expect(list.status, JSON.stringify(list.body)).toBe(200);
  expect(JSON.stringify(list.body)).toContain('Mercado Bom Preço');
  const reqs = await ctl('/crm/requests');
  expect(reqs.some((x: any) => x.path.startsWith('/api/companies'))).toBe(true);
});

test('J10 abre chamado: o agente abre o chamado no CRM K3G (simulado) a partir da conversa; o chamado fica ligado à conversa', async ({ browser }) => {
  cls(2);
  const agent = await open(browser, 'AGENT1');
  await hold(agent.api, s.conv!, 'AGENT1');
  const t = await agent.api.post(`${A}/conversations/${s.conv}/ticket`, { selected_customer_external_id: '7001', subject: 'Sem internet desde ontem', description: 'Cliente relata queda total' }, { 'Idempotency-Key': `j10-${env.run}` });
  expect([200, 201], JSON.stringify(t.body)).toContain(t.status);
  const tickets = await ctl('/crm/tickets');
  expect(tickets.some((x: any) => x.name === 'Sem internet desde ontem' && String(x.companyId) === '7001')).toBe(true);
  const cur = await agent.api.get(`${A}/conversations/${s.conv}/ticket`);
  expect(cur.status).toBe(200);
  expect(JSON.stringify(cur.body)).toMatch(/90000\d/);
  // replay with the same key creates nothing new
  await agent.api.post(`${A}/conversations/${s.conv}/ticket`, { selected_customer_external_id: '7001', subject: 'Sem internet desde ontem', description: 'Cliente relata queda total' }, { 'Idempotency-Key': `j10-${env.run}` });
  expect((await ctl('/crm/tickets')).filter((x: any) => x.name === 'Sem internet desde ontem')).toHaveLength(1);
});

test('J11 ocorrência sem OS: o agente registra uma ocorrência na conversa sem abrir chamado', async ({ browser }) => {
  cls(1);
  const agent = await open(browser, 'AGENT1');
  const ses = await agent.api.post(`${A}/service-sessions`, { conversation_id: s.conv });
  expect([200, 201], JSON.stringify(ses.body)).toContain(ses.status);
  const before = (await ctl('/crm/tickets')).length;
  const c = await agent.api.post(`${A}/service-cases`, { title: 'Oscilação no sinal à noite', description: 'Registro, sem OS', session_id: ses.body.id }, { 'Idempotency-Key': `j11-${env.run}` });
  expect(c.status, JSON.stringify(c.body)).toBe(201);
  const list = (await agent.api.get(`${A}/service-cases`)).body;
  expect(JSON.stringify(list)).toContain('Oscilação no sinal à noite');
  expect((await ctl('/crm/tickets')).length).toBe(before);
});

test('J12 encerra sem perder histórico: finaliza pela API, a conversa fecha e as mensagens e o histórico do contato continuam', async ({ browser }) => {
  cls(2); // the next message / the reply go through the WAHA simulator
  const agent = await open(browser, 'AGENT1');
  await hold(agent.api, s.conv!, 'AGENT1');
  const before = (await msgs(agent.api, s.conv!)).length;
  const f = await agent.api.post(`${A}/inbox/conversations/${s.conv}/finalize`, { reason: 'resolved', note: 'Resolvido por telefone' });
  expect(f.status, JSON.stringify(f.body)).toBe(200);
  expect(sql(`SELECT status FROM conversations WHERE id='${s.conv}'`)).not.toBe('open');
  expect((await msgs(agent.api, s.conv!)).length).toBeGreaterThanOrEqual(before);
  const contact = (await agent.api.get(`${A}/inbox/conversations/${s.conv}`)).body.contact_id;
  const hist = await agent.api.get(`${A}/contacts/${contact}/attendance-history`);
  expect(hist.status).toBe(200);
  expect(JSON.stringify(hist.body)).toContain(s.conv!);
  // the next message of the same customer opens a NEW conversation; the old one keeps its history
  expect((await say('Voltou a cair agora à noite')).status).toBe(200);
  const fresh = await eventually('new conversation', async () => ((await agent.api.get(`${A}/inbox/conversations?limit=100`)).body.items ?? []).filter((c: any) => c.contact_phone === `+${CUSTOMER}` && c.id !== s.conv), (x: any[]) => x.length > 0);
  s.conv = fresh[0].id;
});

test('J13 nova demanda no grupo após encerrar: finaliza o atendimento do grupo; a mensagem seguinte abre sozinha um atendimento novo (ADR-0061)', async ({ browser }) => {
  // ADR-0061 ("Ciclo de vida igual ao 1:1"): with no open conversation (never opened or finalized) the next message opens a
  // NEW one; the finalized one is never reopened.
  cls(2);
  const admin = await open(browser, 'ADMINA');
  await hold(admin.api, s.groupConv!, 'ADMINA');
  const finalized = s.groupConv!;
  const f = await admin.api.post(`${A}/inbox/conversations/${finalized}/finalize`, { reason: 'resolved' });
  expect(f.status, JSON.stringify(f.body)).toBe(200);
  expect((await groupSay(GROUP, 'Agora o portão eletrônico não abre')).status).toBe(200);
  const fresh = await eventually('a new open attendance of the group', () =>
    sql(`SELECT id FROM conversations WHERE tenant_id='${env.ta}' AND wa_group_id='${s.groupId}' AND status='open'`), (v) => v !== '');
  expect(fresh).not.toBe(finalized);
  expect(sql(`SELECT status FROM conversations WHERE id='${finalized}'`)).toBe('closed');
  await eventually('the new demand inside the new attendance', () => msgs(admin.api, fresh), (m: any[]) => m.some((x) => x.body === 'Agora o portão eletrônico não abre'));
  // asking for the group's attendance returns that same new conversation, not a second one
  const att = await admin.api.post(`${A}/groups/${s.groupId}/attendance`, {});
  expect([200, 201]).toContain(att.status);
  expect(att.body.conversation_id).toBe(fresh);
  s.groupConv = fresh;
});

test('J14 demandas simultâneas no grupo: duas ocorrências abertas no mesmo atendimento de grupo', async ({ browser }) => {
  cls(1);
  const agent = await open(browser, 'AGENT1');
  await hold(agent.api, s.groupConv!, 'AGENT1');
  const ses = await agent.api.post(`${A}/service-sessions`, { conversation_id: s.groupConv });
  expect([200, 201], JSON.stringify(ses.body)).toContain(ses.status);
  for (const title of ['Portão eletrônico', 'Câmera da portaria']) {
    const c = await agent.api.post(`${A}/service-cases`, { title, session_id: ses.body.id }, { "Idempotency-Key": `j14-${title === "Portão eletrônico" ? "portao" : "camera"}-${env.run}` });
    expect(c.status, JSON.stringify(c.body)).toBe(201);
  }
  const open2 = sql(`SELECT count(*) FROM service_cases sc WHERE sc.tenant_id='${env.ta}' AND sc.title IN ('Portão eletrônico','Câmera da portaria')`);
  expect(open2).toBe('2');
});

test('J15 IA desligada e o atendimento funciona: rotas de IA respondem indisponível e responder/finalizar seguem', async ({ browser }) => {
  cls(2); // the next message / the reply go through the WAHA simulator
  const agent = await open(browser, 'AGENT1');
  await hold(agent.api, s.conv!, 'AGENT1');
  const sum = await agent.api.post(`${A}/conversations/${s.conv}/ai/summary`, {});
  expect(sum.status).toBe(503);
  const sug = await agent.api.post(`${A}/inbox/conversations/${s.conv}/finalize/suggest`, {});
  expect([404, 503], JSON.stringify(sug.body)).toContain(sug.status);
  const rep = await agent.api.post(`${A}/inbox/conversations/${s.conv}/messages`, { text: 'Atendimento sem IA funcionando' }, { 'Idempotency-Key': `j15-${env.run}` });
  expect(rep.status).toBe(202);
  await eventually('delivered without AI', () => ctl('/waha/sends'), (x: any[]) => x.some((m) => m.text === 'Atendimento sem IA funcionando'));
});

test('J16 integração externa indisponível: CRM fora -> erro claro sem quebrar a conversa; WAHA fora -> envio fica pendente e sai quando volta', async ({ browser }) => {
  cls(2);
  const agent = await open(browser, 'AGENT1');
  await hold(agent.api, s.conv!, 'AGENT1');
  await ctl('/crm/mode', { down: true });
  const t = await agent.api.post(`${A}/conversations/${s.conv}/ticket`, { selected_customer_external_id: '7001', subject: 'Durante a queda do CRM', description: 'x' }, { 'Idempotency-Key': `j16-${env.run}` });
  await ctl('/crm/mode', { down: false });
  expect(t.status, JSON.stringify(t.body)).toBeGreaterThanOrEqual(500);
  expect((await agent.api.get(`${A}/inbox/conversations/${s.conv}`)).status).toBe(200);
  await ctl('/waha/mode', { down: true });
  const rep = await agent.api.post(`${A}/inbox/conversations/${s.conv}/messages`, { text: 'Mensagem durante a queda do WAHA' }, { 'Idempotency-Key': `j16b-${env.run}` });
  expect(rep.status).toBe(202);
  await new Promise((r) => setTimeout(r, 4000));
  const during = sql(`SELECT status FROM messages WHERE id='${rep.body.id}'`);
  expect(during).not.toBe('sent');
  await ctl('/waha/mode', { down: false });
  await eventually('delivered after recovery', () => sql(`SELECT status FROM messages WHERE id='${rep.body.id}'`), (v) => v === 'sent', 90_000);
});

test('J17 webhook duplicado: o mesmo evento (privado e de grupo) entregue duas vezes grava uma mensagem só', async () => {
  cls(2);
  const id = `dup-${env.run}`;
  for (let i = 0; i < 2; i++) expect((await say('Mensagem repetida pelo provedor', { id })).status).toBe(200);
  const gid = `dupg-${env.run}`;
  for (let i = 0; i < 2; i++) expect((await groupSay(GROUP, 'Mensagem de grupo repetida', { id: gid })).status).toBe(200);
  await eventually('stored', () => sql(`SELECT count(*) FROM messages WHERE tenant_id='${env.ta}' AND body='Mensagem de grupo repetida'`), (v) => v !== '0');
  expect(sql(`SELECT count(*) FROM messages WHERE tenant_id='${env.ta}' AND body='Mensagem repetida pelo provedor'`)).toBe('1');
  expect(sql(`SELECT count(*) FROM messages WHERE tenant_id='${env.ta}' AND body='Mensagem de grupo repetida'`)).toBe('1');
});

test('J18 dois agentes no mesmo atendimento: os dois assumem ao mesmo tempo, só um ganha e o outro não responde', async ({ browser }) => {
  cls(1);
  expect((await say('Alguém me atende?', { from: '5595991110009@c.us' })).status).toBe(200);
  const a1 = await open(browser, 'AGENT1');
  const a2 = await open(browser, 'AGENT2');
  const conv = await convOf(a1.api, A, '+5595991110009');
  const [r1, r2] = await Promise.all([a1.api.post(`${A}/inbox/conversations/${conv.id}/assign`), a2.api.post(`${A}/inbox/conversations/${conv.id}/assign`)]);
  expect([r1.status, r2.status].sort()).toEqual([200, 409]);
  const loser = r1.status === 200 ? a2 : a1;
  const no = await loser.api.post(`${A}/inbox/conversations/${conv.id}/messages`, { text: 'intruso' }, { 'Idempotency-Key': `j18-${env.run}` });
  expect(no.status).toBe(403);
});

test('J19 acesso não autorizado: B não lê A (lista, leitura, escrita), e quem não tem nada para em "Sem Acesso" (navegador)', async ({ browser }) => {
  cls(1);
  const b = await open(browser, 'ADMINB');
  expect((await b.api.get(`${A}/inbox/conversations`)).status).toBeGreaterThanOrEqual(403);
  expect((await b.api.get(`${B}/inbox/conversations/${s.conv}`)).status).toBe(404);
  expect((await b.api.post(`${A}/inbox/conversations/${s.conv}/messages`, { text: 'x' }, { 'Idempotency-Key': `j19-${env.run}` })).status).toBeGreaterThanOrEqual(403);
  expect(JSON.stringify((await b.api.get(`${B}/inbox/conversations?limit=100`)).body)).not.toContain(CUSTOMER);
  const ctx = await browser.newContext({ baseURL: env.base });
  ctxs.push(ctx);
  const page = await ctx.newPage();
  await signIn(page, 'OUTSIDER');
  await expect(page).toHaveURL(/no-access/);
  expect((await apiOf(page).get(`${A}/inbox/conversations`)).status).toBeGreaterThanOrEqual(401);
});

test('J20 concessão delegada revogada: o agente do Hub lê A; o administrador do Hub revoga pela API e a leitura e a escrita param', async ({ browser }) => {
  cls(1);
  const hub = await open(browser, 'HUBAGENT');
  const acting = { 'X-Omnira-Acting-As': `hub:${env.hub}` };
  const before = await hub.api.get(`${A}/inbox/conversations?limit=100`, acting);
  expect(before.status, JSON.stringify(before.body)).toBe(200);
  expect(JSON.stringify(before.body)).toContain(CUSTOMER);
  const op = await open(browser, 'OPERATOR');
  const rv = await op.api.put(`/hubs/${env.hub}/access/agents/${person('HUBAGENT').id}/instances/${env.ta}`, { mode: 'none' });
  expect(rv.status, JSON.stringify(rv.body)).toBe(204);
  const after = await hub.api.get(`${A}/inbox/conversations?limit=100`, acting);
  expect(after.status).toBeGreaterThanOrEqual(403);
  const w = await hub.api.post(`${A}/inbox/conversations/${s.conv}/messages`, { text: 'depois da revogação' }, { ...acting, 'Idempotency-Key': `j20-${env.run}` });
  expect(w.status).toBeGreaterThanOrEqual(403);
  const ops = (await hub.api.get('/me/operations')).body.map((o: any) => o.tenant_id);
  expect(ops).not.toContain(env.ta);
});

// ---- J23: empresa do atendimento (seleção explícita, fora dos vínculos, demanda de grupo, outra operação) --------------------------------------------------
const GROUP3 = '120363000000000003@g.us';
const J23_PHONES = { a: '5595991230001', b: '5595991230002', c: '5595991230003', d: '5595991230004' };

test('J23 empresa do atendimento: escolher a empresa na tela (1, 2, nenhuma vínculo e fora dos vínculos), demanda de grupo com outra empresa e outra operação sem acesso (navegador)', async ({ browser }) => {
  cls(2); // the conversations arrive through the simulated WAHA; everything else (API, worker, RLS, browser) is real
  test.setTimeout(420_000);
  await prepareLine(browser);
  const admin = await open(browser, 'ADMINA');
  const agent1 = await open(browser, 'AGENT1');
  const agent2 = await open(browser, 'AGENT2');
  const adminB = await open(browser, 'ADMINB');
  const run = env.run.replace(/\W/g, '');
  const account = async (api: Api, tenantPath: string, name: string) => {
    const r = await api.post(`${tenantPath}/accounts`, { name: `${name} ${run}`, account_type: 'customer' });
    expect(r.status, JSON.stringify(r.body)).toBe(201);
    return { id: r.body.id as string, name: `${name} ${run}` };
  };
  const link = async (contact: string, acc: { id: string }, primary: boolean) => {
    const l = await admin.api.post(`${A}/contacts/${contact}/accounts`, { account_id: acc.id, relationship_type: 'owner', primary });
    expect(l.status, JSON.stringify(l.body)).toBe(200);
  };
  /** A customer writes (simulated WAHA); returns the conversation and the contact the platform made of it. */
  const customerWrites = async (phone: string, name: string) => {
    expect((await say(`Oi, aqui é ${name}`, { from: `${phone}@c.us`, pushName: name })).status).toBe(200);
    const conv = await convOf(agent1.api, A, `+${phone}`);
    const contact = (await admin.api.get(`${A}/inbox/conversations/${conv.id}`)).body.contact_id as string;
    return { conv: conv.id as string, contact };
  };
  /** The attendant holds the conversation and opens its protocol (a real session of the real module). */
  const openSession = async (who: typeof agent1, conv: string, whoId: Parameters<typeof person>[0]) => {
    await hold(who.api, conv, whoId);
    const r = await who.api.post(`${A}/service-sessions`, { conversation_id: conv });
    expect([200, 201], JSON.stringify(r.body)).toContain(r.status);
    return r.body as { id: string; customer_id: string | null; version: number };
  };
  const sessionCompany = (id: string) => sql(`SELECT coalesce(customer_id::text,'') FROM service_sessions WHERE id='${id}'`);
  const linksOf = (contact: string) => sql(`SELECT coalesce(string_agg(account_id::text || ':' || is_primary::text, ',' ORDER BY account_id), '') FROM contact_account_links WHERE contact_id='${contact}'`);
  const lastClassified = (id: string) => sql(`SELECT coalesce(metadata->>'customer_id_from','') || '|' || coalesce(metadata->>'customer_id_to','') || '|' || coalesce(metadata->>'outside_contact_links','') FROM audit_events
    WHERE tenant_id='${env.ta}' AND resource_id='${id}' AND action='service_session.classified' ORDER BY created_at DESC LIMIT 1`);
  const details = async (page: Page, conv: string) => {
    await page.setViewportSize({ width: 1600, height: 900 });
    await page.goto(`/inbox?conversation_id=${conv}`);
    const opener = page.getByRole('button', { name: 'Abrir detalhes do atendimento' });
    if (await opener.isVisible({ timeout: 4000 }).catch(() => false)) await opener.click();
    await expect(page.getByTestId('service-protocol').first()).toBeVisible({ timeout: 30_000 });
    return page.locator('div[aria-label="Empresa do atendimento"]');
  };
  const patched = (page: Page) => page.waitForResponse((r) => r.request().method() === 'PATCH' && /\/service-sessions\//.test(r.url()) && r.status() === 200);

  // ---- seed: companies of A, a company of B, and four customers
  const alfa = await account(admin.api, A, 'J23 Alfa Telecom');
  const beta = await account(admin.api, A, 'J23 Beta Redes');
  const gama = await account(admin.api, A, 'J23 Gama Fibra');
  const zeta = await account(admin.api, A, 'J23 Zeta Provedor');
  const outra = await account(admin.api, A, 'J23 Outra Autorizada');
  const deB = await account(adminB.api, B, 'J23 Empresa da NorteNet');

  await test.step('A: contato com UMA empresa abre o atendimento já com ela selecionada', async () => {
    const c = await customerWrites(J23_PHONES.a, 'Cliente J23 A');
    await link(c.contact, alfa, true);
    const sess = await openSession(agent1, c.conv, 'AGENT1');
    expect(sess.customer_id).toBe(alfa.id);
    const box = await details(agent1.page, c.conv);
    await expect(box.getByText(alfa.name)).toBeVisible();
    await expect(agent1.page.getByText('Escolha a empresa deste atendimento.')).toHaveCount(0);
    await expect(box.getByRole('combobox')).toHaveCount(0);
    expect(sessionCompany(sess.id)).toBe(alfa.id);
  });

  await test.step('B: contato com DUAS empresas: aviso, escolhe uma, recarrega e permanece', async () => {
    const c = await customerWrites(J23_PHONES.b, 'Cliente J23 B');
    await link(c.contact, alfa, true);
    await link(c.contact, beta, false);
    const sess = await openSession(agent1, c.conv, 'AGENT1');
    expect(sess.customer_id, 'with two companies nothing is guessed').toBeNull();
    const box = await details(agent1.page, c.conv);
    await expect(agent1.page.getByText('Escolha a empresa deste atendimento.')).toBeVisible();
    const options = await box.getByRole('combobox').locator('option').allTextContents();
    expect(options.slice(0, 3)).toEqual(['Escolha a empresa', `${alfa.name} (principal)`, beta.name]); // the primary company comes first
    const done = patched(agent1.page);
    await box.getByRole('combobox').selectOption({ label: beta.name });
    await done;
    expect(sessionCompany(sess.id)).toBe(beta.id);
    await agent1.page.reload();
    const again = agent1.page.locator('div[aria-label="Empresa do atendimento"]');
    await expect(again.getByRole('combobox')).toHaveValue(beta.id);
    await expect(agent1.page.getByText('Escolha a empresa deste atendimento.')).toHaveCount(0);
  });

  await test.step('C: contato sem vínculo: busca pelo nome (limite 10) entre as empresas autorizadas e seleciona', async () => {
    const c = await customerWrites(J23_PHONES.c, 'Cliente J23 C');
    const sess = await openSession(agent2, c.conv, 'AGENT2');
    expect(sess.customer_id).toBeNull();
    const box = await details(agent2.page, c.conv);
    const searched = agent2.page.waitForRequest((r) => r.method() === 'GET' && /\/accounts\?/.test(r.url()) && r.url().includes('limit=10'));
    await box.getByLabel('Empresa do atendimento: buscar pelo nome').fill('J23 Zeta');
    await searched;
    const done = patched(agent2.page);
    await box.getByRole('button', { name: zeta.name }).click();
    await done;
    expect(sessionCompany(sess.id)).toBe(zeta.id);
    expect(linksOf(c.contact), 'choosing a company never links it to the contact').toBe('');
  });

  let dContact = '';
  let dSession = '';
  await test.step('D: contato COM vínculos + "Selecionar outra empresa autorizada": vínculos permanentes idênticos, histórico preservado, auditoria com de/para e fora dos vínculos', async () => {
    const c = await customerWrites(J23_PHONES.d, 'Cliente J23 D');
    await link(c.contact, alfa, true);
    await link(c.contact, gama, false);
    dContact = c.contact;
    const sess = await openSession(agent2, c.conv, 'AGENT2');
    dSession = sess.id;
    const box = await details(agent2.page, c.conv);
    let done = patched(agent2.page);
    await box.getByRole('combobox').selectOption({ label: gama.name });
    await done;
    // a case opened under the linked company: its history must survive the correction
    const cs = await agent2.api.post(`${A}/service-cases`, { title: `Ocorrência J23 ${run}`, session_id: sess.id }, { 'Idempotency-Key': `j23-case-${run}` });
    expect(cs.status, JSON.stringify(cs.body)).toBe(201);
    expect(cs.body.customer_id).toBe(gama.id);
    const linksBefore = linksOf(c.contact);
    expect(linksBefore).toContain(alfa.id);
    expect(lastClassified(sess.id)).toBe(`|${gama.id}|`); // a linked company is not flagged

    await box.getByRole('button', { name: 'Selecionar outra empresa autorizada' }).click();
    await box.getByLabel('Empresa do atendimento: buscar pelo nome').fill('J23 Outra');
    done = patched(agent2.page);
    await box.getByRole('button', { name: outra.name }).click();
    await done;
    expect(sessionCompany(sess.id)).toBe(outra.id);
    expect(linksOf(c.contact), 'contact_account_links identical').toBe(linksBefore);
    expect(lastClassified(sess.id)).toBe(`${gama.id}|${outra.id}|true`);
    expect(sql(`SELECT customer_id::text FROM service_cases WHERE id='${cs.body.id}'`), 'the case keeps the company it was opened with').toBe(gama.id);
    // the event of the timeline carries ids only (no name of anyone)
    const ev = sql(`SELECT payload::text FROM context_events WHERE session_id='${sess.id}' AND event_type='service_session.classified' ORDER BY occurred_at DESC, id DESC LIMIT 1`);
    expect(ev).toContain('"outside_contact_links": true');
    expect(ev).not.toContain(outra.name);
    await agent2.page.reload();
    await expect(agent2.page.locator('div[aria-label="Empresa do atendimento"]').getByRole('combobox')).toHaveValue(outra.id);
  });

  let groupConv = '';
  let groupSession = '';
  let groupId = '';
  await test.step('E: grupo com empresa: seletor da sessão somente leitura; a demanda aceita outra empresa e nem a sessão nem o grupo mudam', async () => {
    await ctl('/waha/groups', { session: s.session, groups: [{ id: GROUP, subject: 'Condomínio Sol - Suporte' }, { id: GROUP2, subject: 'Loja Centro - TI' }, { id: GROUP3, subject: `Grupo J23 ${run}` }] });
    const en = await admin.api.post(`${A}/groups`, { provider_group_id: GROUP3, connection_id: s.conn });
    expect([200, 201], JSON.stringify(en.body)).toContain(en.status);
    groupId = en.body.id;
    const ln = await admin.api.put(`${A}/groups/${groupId}/account`, { account_id: alfa.id });
    expect(ln.status, JSON.stringify(ln.body)).toBeLessThan(300);
    const att = await admin.api.post(`${A}/groups/${groupId}/attendance`, {});
    expect([200, 201], JSON.stringify(att.body)).toContain(att.status);
    groupConv = att.body.conversation_id;
    expect((await groupSay(GROUP3, 'Preciso de ajuda com o portal')).status).toBe(200);
    await eventually('group message', () => msgs(admin.api, groupConv), (m: any[]) => m.some((x) => x.body === 'Preciso de ajuda com o portal'));
    const sess = await openSession(agent1, groupConv, 'AGENT1');
    groupSession = sess.id;
    expect(sess.customer_id, "the group's company is the session's").toBe(alfa.id);
    const box = await details(agent1.page, groupConv);
    await expect(box.getByText(alfa.name)).toBeVisible();
    await expect(box.getByRole('combobox')).toHaveCount(0);
    await expect(box.getByRole('textbox')).toHaveCount(0);
    await expect(box.getByRole('button')).toHaveCount(0); // read-only: nothing to change here
    // the server refuses to swap the group's session company, whatever the screen shows
    const swap = await agent1.api.patch(`${A}/service-sessions/${sess.id}`, { customer_id: outra.id }, { 'If-Match': `"${sess.version}"` });
    expect(swap.status, JSON.stringify(swap.body)).toBe(400);

    // a DEMAND of the group with another authorized company
    const groupBefore = sql(`SELECT account_id::text FROM wa_groups WHERE id='${groupId}'`);
    expect(groupBefore).toBe(alfa.id);
    await agent1.page.getByRole('button', { name: 'Adicionar ocorrência' }).click();
    await agent1.page.getByLabel('Nova ocorrência', { exact: true }).fill(`Demanda de outra empresa ${run}`);
    const picker = agent1.page.locator('form').filter({ has: agent1.page.getByLabel('Nova ocorrência', { exact: true }) });
    await expect(picker.getByText(alfa.name)).toBeVisible(); // starts with the group's company
    await picker.getByRole('button', { name: 'Trocar' }).click();
    await picker.getByLabel('Empresa da ocorrência: buscar pelo nome').fill('J23 Outra');
    await picker.getByRole('button', { name: outra.name }).click();
    const created = agent1.page.waitForResponse((r) => r.request().method() === 'POST' && /\/service-cases$/.test(r.url()) && r.status() === 201);
    await picker.getByRole('button', { name: 'Abrir ocorrência' }).click();
    const cs = await (await created).json();
    expect(cs.customer_id).toBe(outra.id);
    expect(sessionCompany(sess.id), "the group's session keeps its company").toBe(alfa.id);
    expect(sql(`SELECT account_id::text FROM wa_groups WHERE id='${groupId}'`), 'wa_groups.account_id never moves').toBe(alfa.id);
    expect(sql(`SELECT coalesce(metadata->>'customer_id_from','') || '|' || coalesce(metadata->>'customer_id_to','') || '|' || coalesce(metadata->>'outside_group_company','') FROM audit_events
      WHERE tenant_id='${env.ta}' AND resource_id='${cs.id}' AND action='service_case.opened'`)).toBe(`${alfa.id}|${outra.id}|true`);
  });

  await test.step('F: agente de outra operação/organização não vê nem seleciona', async () => {
    // tenant B (administrator of NorteNet): the sessions and the companies of A are not there, and a company of A cannot be named in B
    for (const id of [dSession, groupSession]) {
      expect((await adminB.api.get(`${B}/service-sessions/${id}`)).status).toBe(404);
      expect((await adminB.api.get(`${A}/service-sessions/${id}`)).status).toBeGreaterThanOrEqual(403);
      expect((await adminB.api.patch(`${A}/service-sessions/${id}`, { customer_id: outra.id }, { 'If-Match': '"1"' })).status).toBeGreaterThanOrEqual(403);
    }
    const seenByB = JSON.stringify((await adminB.api.get(`${B}/accounts?q=J23&limit=10`)).body);
    expect(seenByB).toContain(deB.name);
    for (const a of [alfa, beta, gama, zeta, outra]) expect(seenByB).not.toContain(a.name);
    await adminB.page.setViewportSize({ width: 1600, height: 900 });
    await adminB.page.goto(`/inbox?conversation_id=${groupConv}`);
    await expect(adminB.page.getByText(alfa.name)).toHaveCount(0);
    await expect(adminB.page.getByText(outra.name)).toHaveCount(0);
    // an attendant of A cannot name B's company on A's session (it does not exist for A)
    const d = await agent2.api.get(`${A}/service-sessions/${dSession}`);
    const bad = await agent2.api.patch(`${A}/service-sessions/${dSession}`, { customer_id: deB.id }, { 'If-Match': `"${d.body.version}"` });
    expect(bad.status, JSON.stringify(bad.body)).toBe(400);
    expect(sessionCompany(dSession)).toBe(outra.id);
    // and the attendant of A is nobody in B
    expect((await agent2.api.get(`${B}/accounts?q=J23`)).status).toBeGreaterThanOrEqual(403);
    expect(linksOf(dContact)).toContain(alfa.id);
  });
});
