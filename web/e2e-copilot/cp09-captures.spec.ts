import fs from 'node:fs';
import { test, type Browser, type BrowserContext, type Page } from '@playwright/test';
import { crmCreateTicket, ctl, enableCopilotPanel, env, eventually, expect, geminiReset, geminiScript, openCopilotTab, openFromUnifiedList, person, session, setHubAgentKeys, setup, T, type Api } from './support';

// CP.09 visual evidence: REAL pages of the REAL stack (not mockups), normal use with a realistic SYNTHETIC dataset (no journey codes on screen), at 1280x720, 1440x900, 1920x1080 and
// a phone (390x844). Gemini, the K3G CRM and WhatsApp are the simulators; nothing here is real customer data. Output: $E2E_OUT/captures/<viewport>/NN-name.png
// Runs after copilot.spec.ts (CJ00 built the WhatsApp line, the CRM connection and company 7001) and cp09-experience.spec.ts.
const A = T(env.ta);
const ACTING = { 'X-Omnira-Acting-As': `hub:${env.hub}` };
const OUT = `${process.env.E2E_OUT ?? '/tmp'}/captures`;
const STATE = `${process.env.E2E_OUT ?? '/tmp'}/copilot-state.json`;
const base: Record<string, string> = fs.existsSync(STATE) ? JSON.parse(fs.readFileSync(STATE, 'utf8')) : {};
const DS = `${process.env.E2E_OUT ?? '/tmp'}/captures-dataset.json`;
const ds: Record<string, string> = fs.existsSync(DS) ? JSON.parse(fs.readFileSync(DS, 'utf8')) : {};
const save = () => fs.writeFileSync(DS, JSON.stringify(ds));
const OPERATION = 'ISP Roraima';
const CUSTOMER = '5595991120001';
const png = Buffer.from('iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mNk+M9QDwADhgGAWjR9awAAAABJRU5ErkJggg==', 'base64');
const ctxs: BrowserContext[] = [];
const open = async (browser: Browser, who: Parameters<typeof session>[1]) => { const x = await session(browser, who); ctxs.push(x.ctx); return x; };
const answer = (text: string, calls?: { name: string; args: Record<string, unknown> }[]) => (calls ? [{ calls }, { text }] : [{ text }]);
const askInPanel = async (page: Page, text: string) => {
  await page.getByLabel('Assistência privada — não vai ao WhatsApp', { exact: true }).fill(text);
  await page.getByRole('button', { name: 'Perguntar ao Copiloto' }).click();
};
const msgsOf = async (api: Api, conv: string) => (await api.get(`${A}/inbox/conversations/${conv}/messages?limit=100`)).body?.items ?? [];
const release = (conv: string) => setup(`UPDATE conversations SET assigned_to_user_id = NULL, assigned_at = NULL, control_kind = NULL, control_holder_id = NULL, control_since = NULL, control_origin = NULL, control_version = control_version + 1 WHERE id = '${conv}'`);
const VIEWPORTS = [[1280, 720], [1440, 900], [1920, 1080], [390, 844]] as const;

test.afterAll(async () => { for (const c of ctxs) await c.close().catch(() => {}); });
test.beforeEach(async () => { await geminiReset(); await ctl('/crm/mode', { down: false }); await ctl('/gemini/mode', { down: false, delayMs: 0 }); });

test('CAP00 dados sintéticos realistas: cliente, foto, chamado com histórico, um chamado resolvido e um grupo', async ({ browser }) => {
  expect(base.session && base.company, 'CJ00 prepared the line and the company').toBeTruthy();
  const agent = await open(browser, 'AGENT1');
  const admin = await open(browser, 'ADMINA');
  const say = (body: string, extra: Record<string, unknown> = {}) => ctl('/waha/message', { session: base.session, from: `${CUSTOMER}@c.us`, body, pushName: 'Mariana Costa', ...extra });
  if (!ds.conv) {
    await say('Bom dia! Estou sem internet aqui no mercado desde ontem à noite. O roteador está com a luz vermelha piscando.');
    const conv = (await eventually('conversation', async () => (await agent.api.get(`${A}/inbox/conversations?limit=100`)).body?.items ?? [], (i: any[]) => i.some((c) => c.contact_phone === `+${CUSTOMER}`))).find((c: any) => c.contact_phone === `+${CUSTOMER}`).id;
    ds.conv = conv;
    await say('Segue a foto do equipamento', { media: { b64: png.toString('base64'), mimetype: 'image/png', filename: 'roteador.png' } });
    await say('Já reiniciei duas vezes e nada. Preciso do caixa funcionando até às 14h.');
    await eventually('messages', async () => (await msgsOf(agent.api, conv)).length, (n: number) => n >= 3);
    const img = (await msgsOf(agent.api, conv)).find((m: any) => m.body === 'Segue a foto do equipamento');
    ds.img = img.id;
    await eventually('media cleared', async () => setup(`SELECT status FROM message_media WHERE message_id='${img.id}'`), (v: string) => v === 'clean', 40_000);
    ds.firstMsg = (await msgsOf(agent.api, conv)).find((m: any) => m.body?.includes('sem internet')).id;
    expect((await agent.api.post(`${A}/inbox/conversations/${conv}/assign`)).status).toBe(200);
    const t = await agent.api.post(`${A}/conversations/${conv}/ticket`, { selected_customer_external_id: '7001', subject: 'Sem internet desde ontem à noite', description: 'Cliente relata queda total e roteador com luz vermelha piscando. Caixa parado.' }, { 'Idempotency-Key': `cap00-${env.run}` });
    expect([200, 201, 409], JSON.stringify(t.body)).toContain(t.status); // 409 TICKET_ALREADY_LINKED: a re-run on a kept stack
    ds.ticket = t.status === 409 ? String(t.body.external_ticket_id) : String((await ctl('/crm/tickets')).find((x: any) => x.name === 'Sem internet desde ontem à noite').id);
    const accounts = (await admin.api.get(`${A}/accounts?limit=100`)).body;
    const acc = (accounts.items ?? accounts).find((x: any) => /Mercado Bom Preço/.test(x.name ?? x.legal_name ?? ''));
    const contactId = (await admin.api.get(`${A}/inbox/conversations/${conv}`)).body.contact_id;
    await admin.api.post(`${A}/contacts/${contactId}/accounts`, { account_id: acc.id, relationship_type: 'owner', primary: true });
    const ses = await agent.api.post(`${A}/service-sessions`, { conversation_id: conv });
    expect([200, 201], JSON.stringify(ses.body)).toContain(ses.status);
    ds.company = ses.body.customer_id;
    // the CRM history of the ticket: what the team already did (the screen reads it through the real timeline endpoint)
    await ctl('/crm/timeline', { ticket: ds.ticket, events: [
      { type: 'ticket.created', author: 'Sistema', date: '2026-12-09T22:41:00Z', content: 'Chamado aberto pelo atendimento via WhatsApp.' },
      { type: 'ITILFollowup', author: 'Rafael Menezes (Suporte N2)', date: '2026-12-10T08:12:00Z', content: 'Sinal óptico normal na OLT. Suspeita de falha no roteador do cliente. Agendar visita técnica.', isPrivate: true },
      { type: 'ITILFollowup', author: 'Débora Lima (Atendimento)', date: '2026-12-10T08:40:00Z', content: 'Cliente informou que reiniciou o equipamento duas vezes sem sucesso.', isPrivate: false },
    ] });
    ds.ticket2 = ds.ticket2 ?? await crmCreateTicket('7001', 'Troca de roteador concluída', 'Equipamento substituído em 02/12 e testado com o cliente.');
    await ctl('/crm/ticket', { id: ds.ticket2, patch: { statusId: 6, status: 'solved', statusLabel: 'Resolvido', crmCompany: { id: '7001', name: 'Mercado Bom Preço' } } });
    await ctl('/crm/ticket', { id: ds.ticket, patch: { statusId: 2, status: 'assigned', statusLabel: 'Em atendimento', crmCompany: { id: '7001', name: 'Mercado Bom Preço' } } });
    save();
  }
  expect(ds.conv && ds.ticket && ds.company).toBeTruthy();
});

for (const [w, h] of VIEWPORTS) {
  test(`CAP ${w}x${h}: Workspace do Tenant e do Hub, Copiloto aberto/recolhido, contexto, chamados, timeline, respostas, proposta, falha, mídia, navegação por fonte, grupo e revogação`, async ({ browser }) => {
    test.setTimeout(300_000);
    expect(ds.conv, 'CAP00 ran').toBeTruthy();
    const dir = `${OUT}/${w}x${h}`;
    fs.mkdirSync(dir, { recursive: true });
    let n = 0;
    const cap = async (page: Page, name: string) => { await expect(page.getByText(/Carregando/)).toHaveCount(0, { timeout: 15_000 }).catch(() => {}); await page.waitForTimeout(1_200); await page.screenshot({ path: `${dir}/${String(++n).padStart(2, '0')}-${name}.png` }); };
    const mobile = w < 768;
    setHubAgentKeys();
    const agent = await open(browser, 'AGENT1');
    const hub = await open(browser, 'HUBAGENT');
    for (const x of [agent, hub]) await x.page.setViewportSize({ width: w, height: h });
    // a clean private session for each pass
    await agent.api.del(`${A}/conversations/${ds.conv}/copilot/session`);
    await hub.api.del(`${A}/conversations/${ds.conv}/copilot/session`, ACTING);

    // ---------------- Workspace do Tenant (o agente da instância) ----------------
    release(ds.conv); // a previous viewport pass leaves the Hub agent holding it
    expect((await agent.api.post(`${A}/inbox/conversations/${ds.conv}/assign`)).status).toBeLessThan(300);
    await enableCopilotPanel(agent.page);
    await agent.page.goto(`/inbox?conversation_id=${ds.conv}`);
    await agent.page.locator('[id^="message-"]').first().waitFor({ timeout: 30_000 }); // (on a phone the list is hidden: the first text match would be a hidden list row)
    await cap(agent.page, 'tenant-workspace-copiloto-contexto');
    const panel = await openCopilotTab(agent.page, null);
    await agent.page.getByRole('tab', { name: 'Contexto' }).click();
    await cap(agent.page, 'tenant-contexto');
    await agent.page.getByRole('tab', { name: 'Chamados' }).click();
    await expect(panel.getByText(new RegExp(`#?${ds.ticket}`)).first()).toBeVisible({ timeout: 30_000 });
    await cap(agent.page, 'tenant-chamados-lista');
    await panel.getByText(new RegExp(`#?${ds.ticket}`)).first().click();
    await expect(panel.getByText(/Sinal óptico normal/)).toBeVisible({ timeout: 30_000 });
    await cap(agent.page, 'tenant-chamado-timeline');
    await agent.page.getByRole('tab', { name: 'Copiloto' }).click();

    // an answer with cited sources and structured parts (a list of tickets built from the CRM result)
    await geminiScript(answer(`A cliente relata queda total desde ontem à noite e já reiniciou o roteador duas vezes [[ref:message:${ds.firstMsg}]]. Há um chamado aberto para isso [[ref:ticket:${ds.ticket}]]; o histórico mostra suspeita de falha no equipamento.`,
      [{ name: 'get_recent_messages', args: {} }, { name: 'list_company_tickets', args: { scope: 'all' } }, { name: 'get_ticket', args: { external_ticket_id: ds.ticket } }]));
    await askInPanel(agent.page, 'Resuma o atendimento e diga se já existe chamado');
    await expect(panel.getByText(/relata queda total desde ontem/)).toBeVisible({ timeout: 30_000 });
    await cap(agent.page, 'tenant-resposta-estruturada-com-fontes');
    if (!mobile) {
      // source -> message and back (the conversation stays visible: the Copilot is not a modal)
      await panel.getByRole('button', { name: /Mensagem/ }).first().click().catch(() => {});
      await cap(agent.page, 'tenant-fonte-para-mensagem');
    }

    // a proposal the agent reviews, edits and confirms (the agent holds the attendance)
    await geminiReset();
    await geminiScript(answer('Preparei um registro para o chamado, revise antes de confirmar.', [{ name: 'propose_ticket_followup', args: { external_ticket_id: ds.ticket, text: `Cliente reiniciou o equipamento duas vezes sem sucesso e precisa do caixa até as 14h. Priorizar a visita técnica (registro de ${w}x${h}).`, private: true } }]));
    await askInPanel(agent.page, 'Registre uma nota privada no chamado com o que a cliente disse');
    const card = panel.locator('section[aria-label="Proposta de ação"]').filter({ hasText: 'Priorizar a visita' }).first();
    await expect(card).toBeVisible({ timeout: 30_000 });
    await cap(agent.page, 'tenant-proposta-de-acao');
    const notes0 = (await ctl('/crm/notes')).length;
    agent.page.once('dialog', (d) => { void d.accept(); });
    await card.getByRole('button', { name: 'Confirmar' }).click();
    await eventually('note in the CRM', async () => (await ctl('/crm/notes')).length, (c: number) => c === notes0 + 1, 30_000);
    await cap(agent.page, 'tenant-proposta-concluida');

    if (!mobile) {
    // multimodal: the agent points at the photo and asks for the analysis
      await geminiReset();
      await geminiScript(answer('A foto mostra um roteador com a luz de alarme vermelha acesa, compatível com perda de sinal da fibra. É uma leitura automática: confirme com o técnico.', [{ name: 'inspect_media', args: { message_id: `message:${ds.img}` } }]));
      await agent.page.locator(`#message-${ds.img}`).getByRole('button', { name: 'Analisar com o Copiloto' }).click();
      await expect(agent.page.getByLabel('Arquivos em foco')).toBeVisible();
      await cap(agent.page, 'tenant-arquivo-em-foco');
      await agent.page.getByRole('button', { name: 'Perguntar ao Copiloto' }).click();
      await expect(panel.getByText(/luz de alarme vermelha/)).toBeVisible({ timeout: 30_000 });
      await cap(agent.page, 'tenant-analise-multimodal');

    }

    if (!mobile) {
      // collapsed and expanded sidebar
      await panel.getByRole('button', { name: 'Recolher painel' }).click();
      await cap(agent.page, 'tenant-copiloto-recolhido');
      await agent.page.getByRole('button', { name: 'Expandir OMNIRA Copilot' }).click();
      await cap(agent.page, 'tenant-copiloto-expandido');
    }

    if (mobile) return; // the Hub unified list and the operations rail are a desktop surface; on a phone the Hub agent uses the Hub inbox page (not captured here)
    // ---------------- Workspace do Hub (o agente do Hub, lista "Todas as operações") ----------------
    release(ds.conv);
    await eventually('projection', async () => setup(`SELECT count(*) FROM hub_inbox_items WHERE conversation_id='${ds.conv}'`), (v: string) => Number(v) >= 1, 30_000);
    await enableCopilotPanel(hub.page, { delegated: true });
    await openFromUnifiedList(hub.page, 'Mariana Costa', OPERATION);
    await cap(hub.page, 'hub-lista-unificada-aguardando-assumir');
    await hub.page.getByRole('button', { name: /^Assumir/ }).first().waitFor({ timeout: 30_000 });
    // the Hub agent asks for a record BEFORE taking the attendance: the plain-language failure and the way forward
    const hubPanel = await openCopilotTab(hub.page, null);
    await geminiReset();
    await geminiScript(answer('Preparei a nota para você revisar.', [{ name: 'propose_ticket_followup', args: { external_ticket_id: ds.ticket, text: `Contato confirmou a queda; técnico a caminho (${w}x${h}).`, private: true } }]));
    await askInPanel(hub.page, 'Registre uma nota privada no chamado');
    const hubCard = hubPanel.locator('section[aria-label="Proposta de ação"]').filter({ hasText: 'técnico a caminho' }).first();
    await expect(hubCard).toBeVisible({ timeout: 30_000 });
    hub.page.once('dialog', (d) => { void d.accept(); });
    await hubCard.getByRole('button', { name: 'Confirmar' }).click();
    await expect(hubCard.getByText(/Assuma o atendimento/)).toBeVisible({ timeout: 30_000 });
    await cap(hub.page, 'hub-falha-sem-assumir');
    // the agent takes it from the unified list and the same action goes through
    await hub.page.getByRole('button', { name: /^Assumir/ }).first().click();
    await eventually('Hub agent holds it', async () => (await hub.api.get(`${A}/inbox/conversations/${ds.conv}`, ACTING)).body?.assigned_to_user_id, (v: string) => v === person('HUBAGENT').id, 20_000);
    await cap(hub.page, 'hub-atendimento-assumido');
    // another operation row: the group of the company (needs group.read on the grant)
    if (base.groupConv) {
      setHubAgentKeys(['group.read']);
      await hub.page.goto('/inbox?visao=todas');
      const grp = hub.page.getByRole('button', { name: new RegExp(`Condomínio Sol.*${OPERATION}`) }).first();
      for (const tab of ['Em andamento', 'Aguardando']) { await hub.page.getByRole('tab', { name: tab }).click().catch(() => {}); if (await grp.isVisible().catch(() => false)) break; }
      if (await grp.isVisible().catch(() => false)) { await grp.click(); await hub.page.waitForTimeout(1500); await cap(hub.page, 'hub-grupo'); }
      setHubAgentKeys();
    }

    // ---------------- Revogação com o Copiloto aberto (Hub) ----------------
    await openFromUnifiedList(hub.page, 'Mariana Costa', OPERATION);
    await expect(hub.page.getByTestId('copilot-panel')).toBeVisible({ timeout: 30_000 });
    const op = await open(browser, 'OPERATOR');
    try {
      const rv = await op.api.put(`/hubs/${env.hub}/access/agents/${person('HUBAGENT').id}/instances/${env.ta}`, { mode: 'none' });
      expect(rv.status, JSON.stringify(rv.body)).toBe(204);
      await expect(hub.page.getByTestId('copilot-panel')).toHaveCount(0, { timeout: 30_000 });
      await cap(hub.page, 'hub-revogacao-copiloto-fechado');
    } finally { setHubAgentKeys(); }
  });
}
