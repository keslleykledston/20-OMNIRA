import fs from 'node:fs';
import { test, type Browser, type BrowserContext } from '@playwright/test';
import { ctl, enableCopilotPanel, env, eventually, expect, geminiRequests, geminiReset, geminiScript, openFromUnifiedList, person, session, setHubAgentKeys, setup, shot, sql, T, type Api } from './support';

// CP.09 — product-experience journeys on the same real stack as copilot.spec.ts (scripts/e2e-journeys.sh --copilot): the Hub agent assumes an attendance FROM THE UNIFIED LIST and then
// writes to the CRM with the confirmation, two people claim at the same moment, the agent points at a file and asks for its analysis, and a revocation closes the open Copilot
// (measured, with and without an external operation in flight). Gemini, the K3G CRM and WhatsApp are the SIMULATORS of web/e2e-journeys/fake-providers.mjs. They run AFTER
// copilot.spec.ts (CJ00 prepared the conversation, the company, the CRM ticket and the image) and read its shared state file.
const A = T(env.ta);
const ACTING = { 'X-Omnira-Acting-As': `hub:${env.hub}` };
const UNIFIED_OPERATION = 'ISP Roraima';
const STATE = `${process.env.E2E_OUT ?? '/tmp'}/copilot-state.json`;
const s: Record<string, string> = fs.existsSync(STATE) ? JSON.parse(fs.readFileSync(STATE, 'utf8')) : {};
const ctxs: BrowserContext[] = [];
const open = async (browser: Browser, who: Parameters<typeof session>[1]) => { const x = await session(browser, who); ctxs.push(x.ctx); return x; };
const cls = (n: 1 | 2 | 3 | 5, note = '') => test.info().annotations.push({ type: 'class', description: `${n}${note ? ` ${note}` : ''}` });
const answer = (text: string, calls?: { name: string; args: Record<string, unknown> }[]) => (calls ? [{ calls }, { text }] : [{ text }]);
const ask = (api: Api, conv: string, text: string, extra: Record<string, unknown> = {}, headers: Record<string, string> = {}) =>
  api.post(`${A}/conversations/${conv}/copilot/messages`, { text, company_id: s.company, client_request_id: `cp9-${env.run}-${Math.random().toString(36).slice(2)}`, ...extra }, headers);
const askInPanel = async (page: import('@playwright/test').Page, text: string) => {
  await page.getByLabel('Assistência privada — não vai ao WhatsApp', { exact: true }).fill(text);
  await page.getByRole('button', { name: 'Perguntar ao Copiloto' }).click();
};
const auditCount = (action: string) => Number(sql(`SELECT count(*) FROM audit_events WHERE tenant_id='${env.ta}' AND action='${action}'`));
/** Puts the attendance back in the queue (nobody holds it), the state a conversation has before anyone assumes it. */
const release = (conv: string) => setup(`UPDATE conversations SET assigned_to_user_id = NULL, assigned_at = NULL, control_kind = NULL, control_holder_id = NULL, control_since = NULL, control_origin = NULL, control_version = control_version + 1 WHERE id = '${conv}'`);
const holderOf = async (api: Api, conv: string, headers: Record<string, string> = {}) => (await api.get(`${A}/inbox/conversations/${conv}`, headers)).body?.assigned_to_user_id ?? null;

// HML.04: every test closes what it opened. A context left open keeps its Hub event stream (4 per person at most: the 5th gets 429 and a 1/2/4 s backoff), which starved the next test's panel.
const closeOpened = async () => { for (const c of ctxs.splice(0)) await c.close().catch(() => {}); };
test.afterEach(closeOpened);
test.afterAll(closeOpened);
test.beforeEach(async () => { await geminiReset(); await ctl('/crm/mode', { down: false }); await ctl('/gemini/mode', { down: false, delayMs: 0 }); });

test('CJ24 o agente do Hub assume o atendimento pela lista unificada e, depois de assumir, registra a nota no CRM com a confirmação', async ({ browser }) => {
  cls(2);
  expect(s.conv && s.ticket && s.company, 'CJ00 prepared the attendance').toBeTruthy();
  setHubAgentKeys();
  release(s.conv);
  await eventually('the unified list knows the attendance', async () => sql(`SELECT count(*) FROM hub_inbox_items WHERE conversation_id='${s.conv}'`), (v: string) => Number(v) >= 1, 30_000);
  const hub = await open(browser, 'HUBAGENT');
  await enableCopilotPanel(hub.page, { delegated: true });
  const claimsBefore = auditCount('hub.conversation.claimed');
  await openFromUnifiedList(hub.page, 'Cliente Jornada', UNIFIED_OPERATION);
  await shot(hub.page, 'cj24-lista-unificada-antes-de-assumir');
  await expect(hub.page.getByRole('button', { name: /^Assumir/ }).first()).toBeVisible({ timeout: 30_000 });
  await hub.page.getByRole('button', { name: /^Assumir/ }).first().click();
  await eventually('the Hub agent holds the attendance', () => holderOf(hub.api, s.conv!, ACTING), (v: string | null) => v === person('HUBAGENT').id, 20_000);
  expect(auditCount('hub.conversation.claimed'), 'one claim is audited').toBe(claimsBefore + 1);
  await shot(hub.page, 'cj24-atendimento-assumido');

  // after the claim the same agent confirms a CRM note from the Copilot: the write that was refused before the claim (CJ21) now goes through, once
  const notes0 = (await ctl('/crm/notes')).length;
  await geminiScript(answer('CP09: preparei a nota para você revisar.', [{ name: 'propose_ticket_followup', args: { external_ticket_id: s.ticket, text: 'CP09: cliente confirmou a queda após o Hub assumir.', private: true } }]));
  await hub.page.getByRole('tab', { name: 'Copiloto' }).click();
  await askInPanel(hub.page, 'Registre uma nota privada no chamado');
  const card = hub.page.getByTestId('copilot-panel').locator('section[aria-label="Proposta de ação"]').filter({ hasText: 'Hub assumir' }).first();
  await expect(card).toBeVisible({ timeout: 30_000 });
  expect((await ctl('/crm/notes')).length, 'nothing is written before the person confirms').toBe(notes0);
  hub.page.once('dialog', (d) => { void d.accept(); });
  await card.getByRole('button', { name: 'Confirmar' }).click();
  await eventually('the note reached the CRM', async () => (await ctl('/crm/notes')).length, (n: number) => n === notes0 + 1, 30_000);
  const session_ = (await hub.api.get(`${A}/conversations/${s.conv}/copilot/session?company_id=${s.company}`, ACTING)).body;
  expect(session_.proposals.find((p: any) => String(p.summary ?? '').includes('Hub assumir') || JSON.stringify(p.payload).includes('Hub assumir'))?.state).toBe('done');
  await shot(hub.page, 'cj24-nota-registrada-apos-assumir');
});

test('CJ25 dois atendentes assumem no mesmo instante (o da instância e o do Hub): exatamente um vence, o outro recebe 409, a auditoria registra um claim', async ({ browser }) => {
  cls(2);
  setHubAgentKeys();
  const agent = await open(browser, 'AGENT1');
  const hub = await open(browser, 'HUBAGENT');
  for (let round = 1; round <= 3; round++) {
    release(s.conv);
    await eventually('released', async () => holderOf(agent.api, s.conv!), (v: string | null) => v === null, 10_000);
    const hubClaims = auditCount('hub.conversation.claimed');
    const [a, h] = await Promise.all([agent.api.post(`${A}/inbox/conversations/${s.conv}/assign`), hub.api.post(`${A}/inbox/conversations/${s.conv}/assign`, {}, ACTING)]);
    const codes = [a.status, h.status].sort();
    expect(codes, `round ${round}: ${JSON.stringify([a.body, h.body])}`).toEqual([200, 409]);
    const holder = await holderOf(agent.api, s.conv!);
    expect(holder, 'the holder is the one that got 200').toBe(a.status === 200 ? person('AGENT1').id : person('HUBAGENT').id);
    if (h.status === 200) expect(auditCount('hub.conversation.claimed'), 'the Hub claim is audited once').toBe(hubClaims + 1);
    else expect(auditCount('hub.conversation.claimed'), 'a lost Hub claim is not audited as a claim').toBe(hubClaims);
  }
});

test('CJ26 mídia no Hub: o agente aponta um arquivo da conversa ("Analisar com o Copiloto"); só esse arquivo vai ao provedor, e o de outra conversa é recusado', async ({ browser }) => {
  cls(2);
  expect(s.imgMsg, 'CJ10 left the image').toBeTruthy();
  setHubAgentKeys();
  const hub = await open(browser, 'HUBAGENT');
  await enableCopilotPanel(hub.page, { delegated: true });
  await openFromUnifiedList(hub.page, 'Cliente Jornada', UNIFIED_OPERATION);
  await expect(hub.page.getByTestId('copilot-panel')).toBeVisible({ timeout: 30_000 });
  const bubble = hub.page.locator(`#message-${s.imgMsg}`);
  await expect(bubble).toBeVisible({ timeout: 30_000 });
  await bubble.getByRole('button', { name: 'Analisar com o Copiloto' }).click();
  await expect(hub.page.getByLabel('Arquivos em foco')).toBeVisible();
  expect((await geminiRequests()).length, 'pointing at a file sends nothing').toBe(0);
  await shot(hub.page, 'cj26-arquivo-em-foco');
  await geminiScript(answer('CP09: a imagem mostra um roteador com a luz de alarme apagada.', [{ name: 'inspect_media', args: { message_id: `message:${s.imgMsg}` } }]));
  await hub.page.getByRole('button', { name: 'Perguntar ao Copiloto' }).click();
  await expect(hub.page.getByText('CP09: a imagem mostra um roteador')).toBeVisible({ timeout: 30_000 });
  const reqs = await geminiRequests();
  expect(reqs[0].body?.contents?.at(-1)?.parts?.map((p: any) => p.text ?? '').join(' ')).toContain(s.imgMsg);
  expect(reqs.flatMap((x) => x.inline).length, 'exactly the one selected file reached the provider').toBe(1);
  expect(reqs[0].inline.length, 'the first call carries no media').toBe(0);
  await shot(hub.page, 'cj26-analise-da-imagem');

  // another attendance's file: even named, it is refused and no byte leaves
  await geminiReset();
  const OTHER = '5595991110099';
  const png = Buffer.from('iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mNk+M9QDwADhgGAWjR9awAAAABJRU5ErkJggg==', 'base64');
  expect((await ctl('/waha/message', { session: s.session, from: `${OTHER}@c.us`, body: 'Foto de outro cliente [CP09]', pushName: 'Cliente Tres', media: { b64: png.toString('base64'), mimetype: 'image/png', filename: 'outro.png' } })).status).toBe(200);
  const agent = await open(browser, 'AGENT1');
  const other = await eventually('the other attendance', async () => (await agent.api.get(`${A}/inbox/conversations?limit=100`)).body?.items ?? [], (i: any[]) => i.some((c) => c.contact_phone === `+${OTHER}`));
  const otherConv = other.find((c: any) => c.contact_phone === `+${OTHER}`).id;
  const otherMsg = (await eventually('its message', async () => (await agent.api.get(`${A}/inbox/conversations/${otherConv}/messages?limit=20`)).body?.items ?? [], (i: any[]) => i.length > 0))[0].id;
  await geminiScript(answer('CP09: não consegui ver esse arquivo.', [{ name: 'inspect_media', args: { message_id: `message:${otherMsg}` } }]));
  const r = await ask(hub.api, s.conv!, 'Veja a foto do outro cliente', { focus_message_ids: [otherMsg] }, ACTING);
  expect(r.status, JSON.stringify(r.body)).toBe(200);
  expect((await geminiRequests()).flatMap((x) => x.inline).length, 'no file of another attendance reaches the provider').toBe(0);
});

test('CJ27 revogação: com o Copiloto aberto, o administrador revoga; o painel fecha pelo sinal do servidor (tempo medido), e uma resposta em voo não aparece nem escreve no CRM', async ({ browser }) => {
  cls(2);
  const op = await open(browser, 'OPERATOR');
  const hub = await open(browser, 'HUBAGENT');
  const timings: Record<string, number> = {};
  try {
    for (const scenario of ['idle', 'external-operation-in-flight'] as const) {
      setHubAgentKeys();
      await geminiReset();
      await enableCopilotPanel(hub.page, { delegated: true });
      await openFromUnifiedList(hub.page, 'Cliente Jornada', UNIFIED_OPERATION);
      await expect(hub.page.getByTestId('copilot-panel')).toBeVisible({ timeout: 30_000 });
      await hub.page.getByRole('tab', { name: 'Copiloto' }).click();
      const notes0 = (await ctl('/crm/notes')).length;
      if (scenario === 'external-operation-in-flight') {
        await ctl('/gemini/mode', { down: false, delayMs: 8_000 });
        await geminiScript(answer('CP09: RESPOSTA QUE NÃO DEVE APARECER', [{ name: 'propose_ticket_followup', args: { external_ticket_id: s.ticket, text: 'CP09: nota em voo', private: true } }]));
        await askInPanel(hub.page, 'Registre uma nota privada no chamado');
        await expect(hub.page.getByText('Consultando fontes autorizadas…')).toBeVisible();
      }
      const t0 = Date.now();
      const rv = await op.api.put(`/hubs/${env.hub}/access/agents/${person('HUBAGENT').id}/instances/${env.ta}`, { mode: 'none' });
      expect(rv.status, JSON.stringify(rv.body)).toBe(204);
      await expect(hub.page.getByTestId('copilot-panel'), `${scenario}: the open tab drops the panel`).toHaveCount(0, { timeout: 30_000 });
      timings[scenario] = Date.now() - t0;
      await hub.page.waitForTimeout(scenario === 'external-operation-in-flight' ? 9_000 : 500);
      await expect(hub.page.getByText('CP09: RESPOSTA QUE NÃO DEVE APARECER')).toHaveCount(0);
      expect((await ctl('/crm/notes')).length, `${scenario}: a revoked agent writes nothing to the CRM`).toBe(notes0);
      expect((await hub.api.get(`${A}/conversations/${s.conv}/copilot/status`, ACTING)).status).toBeGreaterThanOrEqual(403);
      await shot(hub.page, `cj27-revogacao-${scenario}`);
      await ctl('/gemini/mode', { down: false, delayMs: 0 });
    }
    test.info().annotations.push({ type: 'revocation-ms', description: JSON.stringify(timings) });
    fs.writeFileSync(`${process.env.E2E_OUT ?? '/tmp'}/revocation-timings.json`, JSON.stringify(timings));
    // the server signal (not the 15 s look) closes the panel: well under the polling interval, with margin for a loaded CI host
    for (const [k, v] of Object.entries(timings)) expect(v, `${k}: ${v} ms`).toBeLessThan(12_000);
  } finally {
    setHubAgentKeys();
  }
});
