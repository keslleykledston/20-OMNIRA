import fs from 'node:fs';
import { execFileSync } from 'node:child_process';
import { test, type Browser, type BrowserContext, type Page } from '@playwright/test';
import { ctl, enableCopilotPanel, env, eventually, expect, geminiRequests, geminiReset, geminiScript, openCopilotTab, person, setHubAgentKeys, setup, signIn, T, apiOf, type Who } from '../e2e-copilot/support';

// HML.01: browser evidence (Chromium 1440x900, real Keycloak OIDC code flow, real omnira-api/worker) against the KEPT synthetic stack. Gemini, the K3G CRM, WhatsApp and clamd are the
// simulators of e2e-journeys/fake-providers.mjs. Every browser request of every context is recorded; the run FAILS if any goes to a host other than 127.0.0.1.
// Output ($E2E_OUT): screens/NN-name.png, hml01-results.json (item -> status + evidence), hml01-network.json (origins, redirects, cookie attributes WITHOUT values).
const OUT = process.env.E2E_OUT ?? '/tmp/pw-hml01';
const SHOTS = `${OUT}/screens`;
fs.mkdirSync(SHOTS, { recursive: true });
const A = T(env.ta);
const state: { conv?: string; ticket?: string; img?: string; groupConv?: string } = (() => {
  const s = JSON.parse(fs.readFileSync(process.env.E2E_DATASET ?? '/data/cafegpt/tmp/omnira-evidence/copilot/cp09/lab-sim/captures-dataset.json', 'utf8'));
  const c = JSON.parse(fs.readFileSync(process.env.E2E_COPILOT_STATE ?? '/data/cafegpt/tmp/omnira-evidence/copilot/cp09/lab-sim/copilot-state.json', 'utf8'));
  return { conv: s.conv, ticket: s.ticket, img: s.img, groupConv: c.groupConv };
})();

// ---- recording ---------------------------------------------------------------------------------------------------------------------------------------------------------
type Result = { item: string; title: string; status: 'PASS' | 'FAIL' | 'NOT SEEDED'; evidence: string[]; detail?: string };
const results: Result[] = [];
const net = { requests: 0, origins: {} as Record<string, number>, external: [] as string[], redirects: [] as { status: number; from: string; location: string }[], cookies: [] as { name: string; domain: string; path: string; httpOnly: boolean; secure: boolean; sameSite: string; setBy: string }[], websockets: [] as string[] };
const redact = (u: string) => u.replace(/([?&](?:code|state|session_state|iss|nonce|code_challenge|id_token_hint|client_secret|token)=)[^&]+/g, '$1<redacted>');
const LOOPBACK = new Set(['127.0.0.1']);
const ctxs: BrowserContext[] = [];

async function newCtx(browser: Browser): Promise<BrowserContext> {
  const ctx = await browser.newContext({ baseURL: env.base, viewport: { width: 1440, height: 900 }, locale: 'pt-BR' });
  ctxs.push(ctx);
  ctx.on('request', (r) => {
    let u: URL;
    try { u = new URL(r.url()); } catch { return; }
    if (!/^(https?|wss?):$/.test(u.protocol)) return; // data:/blob:/about: never leave the browser
    net.requests++;
    net.origins[u.origin] = (net.origins[u.origin] ?? 0) + 1;
    if (!LOOPBACK.has(u.hostname)) net.external.push(`${r.method()} ${redact(r.url())}`);
  });
  ctx.on('response', (r) => {
    void (async () => {
      try {
        const h = await r.allHeaders();
        if (r.status() >= 300 && r.status() < 400 && h.location) net.redirects.push({ status: r.status(), from: redact(r.url()), location: redact(new URL(h.location, r.url()).toString()) });
        const sc = h['set-cookie'];
        if (sc) for (const line of sc.split('\n')) {
          const parts = line.split(';').map((s) => s.trim());
          const attr = (k: string) => parts.find((p) => p.toLowerCase().startsWith(`${k}=`))?.split('=')[1] ?? '';
          net.cookies.push({ name: parts[0].split('=')[0], domain: attr('domain') || '(host-only)', path: attr('path'), httpOnly: parts.some((p) => p.toLowerCase() === 'httponly'), secure: parts.some((p) => p.toLowerCase() === 'secure'), sameSite: attr('samesite') || '(none)', setBy: new URL(r.url()).origin });
        }
      } catch { /* response gone with the page */ }
    })();
  });
  return ctx;
}
const watch = (page: Page) => page.on('websocket', (w) => { net.websockets.push(redact(w.url())); try { if (!LOOPBACK.has(new URL(w.url()).hostname)) net.external.push(`WS ${w.url()}`); } catch { /* */ } });

const signed: Partial<Record<Who, { ctx: BrowserContext; page: Page }>> = {};
async function as(browser: Browser, who: Who) {
  if (!signed[who]) {
    const ctx = await newCtx(browser);
    const page = await ctx.newPage();
    watch(page);
    await signIn(page, who);
    signed[who] = { ctx, page };
  }
  const { ctx, page } = signed[who]!;
  return { ctx, page, api: apiOf(page), me: person(who) };
}

const shot = async (page: Page, name: string): Promise<string> => {
  await expect(page.getByText(/Carregando/)).toHaveCount(0, { timeout: 15_000 }).catch(() => {});
  await page.waitForTimeout(900);
  const f = `${name}.png`;
  await page.screenshot({ path: `${SHOTS}/${f}`, fullPage: false });
  return `screens/${f}`;
};
/** Runs an item; records PASS with the evidence the body collected, or FAIL (+ failure shot) and rethrows so Playwright also reports it. */
async function item(id: string, title: string, page: () => Page | undefined, body: (ev: string[]) => Promise<'NOT SEEDED' | void>, notSeeded?: (ev: string[]) => string) {
  const ev: string[] = [];
  try {
    const r = await body(ev);
    results.push({ item: id, title, status: r === 'NOT SEEDED' ? 'NOT SEEDED' : 'PASS', evidence: ev, detail: r === 'NOT SEEDED' ? notSeeded?.(ev) : undefined });
  } catch (e) {
    const p = page();
    if (p) ev.push(await shot(p, `FAIL-${id}`).catch(() => ''));
    results.push({ item: id, title, status: 'FAIL', evidence: ev.filter(Boolean), detail: String((e as Error).message).split('\n').slice(0, 6).join(' | ') });
    throw e;
  }
}

// A failing test restarts the Playwright worker (module state is lost): results and network evidence are MERGED into files by every worker.
const RES = `${OUT}/hml01-results.json`;
const NET = `${OUT}/hml01-network.json`;
const readJson = <T>(f: string, d: T): T => (fs.existsSync(f) ? JSON.parse(fs.readFileSync(f, 'utf8')) : d);
function persist() {
  const prev = readJson<Result[]>(RES, []);
  const merged = [...prev.filter((r) => !results.some((x) => x.item === r.item)), ...results].sort((a, b) => a.item.localeCompare(b.item));
  fs.writeFileSync(RES, JSON.stringify(merged, null, 2));
  const p = readJson<typeof net>(NET, { requests: 0, origins: {}, external: [], redirects: [], cookies: [], websockets: [] });
  p.requests += net.requests; net.requests = 0;
  for (const [k, v] of Object.entries(net.origins)) p.origins[k] = (p.origins[k] ?? 0) + v;
  net.origins = {};
  p.external.push(...net.external); net.external = [];
  p.redirects.push(...net.redirects.filter((r) => !p.redirects.some((q) => q.from === r.from && q.location === r.location))); net.redirects = [];
  p.cookies.push(...net.cookies.filter((c) => !p.cookies.some((q) => q.name === c.name && q.setBy === c.setBy && q.sameSite === c.sameSite && q.secure === c.secure))); net.cookies = [];
  p.websockets.push(...net.websockets); net.websockets = [];
  fs.writeFileSync(NET, JSON.stringify({ ...p, cookiesNote: 'attributes only; values are never recorded' }, null, 2));
  return p;
}
test.afterEach(async () => { await new Promise((r) => setTimeout(r, 400)); persist(); });
test.afterAll(async () => { for (const c of ctxs) await c.close().catch(() => {}); persist(); });
test.beforeEach(async () => { await geminiReset(); await ctl('/crm/mode', { down: false }); await ctl('/gemini/mode', { down: false, delayMs: 0 }); });

// ---- 0. isolation: no real integration is reachable -------------------------------------------------------------------------------------------------------------------
test('H00 isolamento: api/worker só falam com simuladores em 127.0.0.1', async () => {
  const pids = execFileSync('pgrep', ['-f', (process.env.E2E_STACK_DIR ?? 'tmp.BHS4G6lg65') + '/bin/(api|worker)'], { encoding: 'utf8' }).trim().split('\n').filter(Boolean);
  expect(pids.length).toBeGreaterThanOrEqual(2);
  const urls: Record<string, string> = {};
  for (const pid of pids) {
    const cmd = fs.readFileSync(`/proc/${pid}/cmdline`, 'utf8').replace(/\0/g, ' ');
    const bin = /\/bin\/(api|worker)/.exec(cmd)?.[1] ?? pid;
    const e = Object.fromEntries(fs.readFileSync(`/proc/${pid}/environ`, 'utf8').split('\0').filter(Boolean).map((l) => [l.slice(0, l.indexOf('=')), l.slice(l.indexOf('=') + 1)]));
    expect(e.OMNIRA_ENV, `${bin} OMNIRA_ENV`).toBe('test');
    for (const [k, v] of Object.entries(e)) {
      if (!k.startsWith('OMNIRA_') || /KEY|SECRET|PASSWORD|TOKEN/.test(k)) continue;
      if (/URL$|ADDR$/.test(k)) {
        let host = '';
        try { host = new URL(/^[a-z][a-z0-9+.-]*:\/\//i.test(v) ? v : `tcp://${v}`).hostname; } catch { throw new Error(`${bin}.${k} is not a URL/address`); }
        urls[`${bin}.${k}`] = v.replace(/:\/\/[^:@/]+:[^@/]+@/, '://<user>:<redacted>@');
        expect(['127.0.0.1', 'localhost'], `${bin}.${k}=${urls[`${bin}.${k}`]} must be loopback`).toContain(host);
      }
    }
    expect(e.OMNIRA_AI_GEMINI_BASE_URL, `${bin} Gemini base`).toMatch(/^http:\/\/127\.0\.0\.1:\d+$/);
    expect(e.OMNIRA_WAHA_BASE_URL, `${bin} WAHA base`).toMatch(/^http:\/\/127\.0\.0\.1:\d+$/);
    expect(e.OMNIRA_AI_MODEL).toBe('gemini-fake');
    expect(e.OMNIRA_AI_API_KEY ?? '').not.toMatch(/^AIza/); // a real Google key starts with AIza
    if (e.OMNIRA_CRM_PRIVATE_ALLOW) urls[`${bin}.OMNIRA_CRM_PRIVATE_ALLOW`] = e.OMNIRA_CRM_PRIVATE_ALLOW.replace(/[0-9a-f-]{36}=/g, '<tenant>=');
  }
  // sockets: every established TCP connection of api/worker goes to loopback; the fake providers own the ports api/worker are configured with
  const ss = execFileSync('ss', ['-tnpH'], { encoding: 'utf8' }).split('\n').filter((l) => pids.some((p) => l.includes(`pid=${p},`)));
  const remotes = ss.map((l) => l.trim().split(/\s+/)[4]).filter(Boolean);
  const nonLoop = remotes.filter((r) => !/^(127\.0\.0\.1|\[::1\]|::1)/.test(r));
  expect(nonLoop, `non-loopback sockets of api/worker: ${nonLoop.join(',')}`).toEqual([]);
  const owner = (port: string) => execFileSync('sh', ['-c', `ss -ltnpH | grep "127.0.0.1:${port} " | grep -o 'pid=[0-9]*' | head -1`], { encoding: 'utf8' }).trim();
  const fakePid = owner(new URL(env.crm).port);
  expect(fakePid, 'CRM simulator listening').toMatch(/pid=\d+/);
  const fakeCmd = fs.readFileSync(`/proc/${fakePid.slice(4)}/cmdline`, 'utf8').replace(/\0/g, ' ');
  expect(fakeCmd).toContain('fake-providers.mjs');
  for (const [k, v] of Object.entries(urls)) if (/WAHA_BASE_URL|GEMINI_BASE_URL|CLAMAV_ADDR/.test(k)) expect(owner(new URL(v.includes('://') ? v : `http://${v}`).port), `${k} -> the simulator process`).toBe(fakePid);
  // the K3G CRM connection's base URL is stored encrypted: the simulator's own request log proves where the api actually calls it
  const crmReqs: any[] = await (await fetch(`${env.ctl}/crm/requests`, { method: 'POST', body: '{}' })).json();
  const wahaSends: any[] = await (await fetch(`${env.ctl}/waha/sends`, { method: 'POST', body: '{}' })).json();
  fs.writeFileSync(`${OUT}/hml01-isolation.json`, JSON.stringify({ pids, outbound_urls_configured: urls, established_remote_sockets: remotes, crm_requests_seen_by_simulator: crmReqs.length, waha_sends_seen_by_simulator: wahaSends.length, owner_of_ports: fakePid }, null, 2));
  expect(crmReqs.length).toBeGreaterThan(0);
  results.push({ item: 'ISO', title: 'Nenhuma integração real acionável (env api/worker, sockets, simuladores)', status: 'PASS', evidence: ['hml01-isolation.json'] });
});

// ---- 1. Login Keycloak, redirects, sessão ------------------------------------------------------------------------------------------------------------------------------
test('H01 login Keycloak (admin do tenant A), redirects e sessão', async ({ browser }) => {
  const ctx = await newCtx(browser);
  const page = await ctx.newPage();
  watch(page);
  const navs: string[] = [];
  page.on('framenavigated', (f) => { if (f === page.mainFrame()) navs.push(redact(f.url())); });
  await item('01', 'Login Keycloak', () => page, async (ev) => {
    await signIn(page, 'ADMINA');
    signed.ADMINA = { ctx, page };
    const kcAuth = navs.find((u) => u.startsWith(`${env.kc}/realms/omnira/protocol/openid-connect/auth`));
    expect(kcAuth, `navigations: ${navs.join(' > ')}`).toBeTruthy();
    expect(new URL(kcAuth!).searchParams.get('redirect_uri')).toBe(`${env.base}/api/v1/auth/oidc/callback`);
    expect(new URL(kcAuth!).searchParams.get('code_challenge_method')).toBe('S256');
    expect(navs.some((u) => u === `${env.base}/login?oidc=complete`), 'return to the app (login?oidc=complete)').toBe(true);
    await page.waitForURL(`${env.base}/inbox`, { timeout: 30_000 });
    await expect(page.getByText('Ana Admin').first()).toBeVisible();
    ev.push(await shot(page, 'login-ok-inbox'));
    const before = page.url();
    await page.reload();
    await expect(page.getByText('Ana Admin').first()).toBeVisible({ timeout: 30_000 });
    expect(page.url()).toBe(before);
    expect((await apiOf(page).get('/auth/session')).status).toBe(200);
    // opening a deep link in a NEW tab of the same context keeps the session
    const tab2 = await ctx.newPage();
    await tab2.goto('/tickets');
    await expect(tab2.getByRole('heading', { name: 'Tickets' }).first()).toBeVisible({ timeout: 30_000 });
    expect(tab2.url()).toBe(`${env.base}/tickets`);
    await tab2.close();
    const jar = (await ctx.cookies()).map((c) => ({ name: c.name, domain: c.domain, path: c.path, httpOnly: c.httpOnly, secure: c.secure, sameSite: c.sameSite }));
    fs.writeFileSync(`${OUT}/hml01-cookies-after-login.json`, JSON.stringify(jar, null, 2));
    fs.writeFileSync(`${OUT}/hml01-oidc-navigation.json`, JSON.stringify(navs, null, 2));
    ev.push('hml01-oidc-navigation.json', 'hml01-cookies-after-login.json');
  });
});

// ---- 2. Workspace Tenant, 4. caixa unificada do tenant, 5. atendimento privado, 7. empresa -------------------------------------------------------------------------------
test('H02 Workspace Tenant e H04 caixa unificada (privadas e grupos numa lista)', async ({ browser }) => {
  const { page } = await as(browser, 'ADMINA');
  await item('02', 'Workspace Tenant', () => page, async (ev) => {
    await page.goto('/inbox');
    // the menu is icon-only at 1440 wide: the instance is the avatar "IS" of the tenant card
    const card = page.locator('[title^="ISP Roraima — "]'); // the tenant card of the sidebar (name + role), shown as the avatar when the menu is collapsed
    await expect(card).toBeVisible({ timeout: 30_000 });
    const cardTitle = (await card.getAttribute('title')) ?? '';
    expect(cardTitle).toMatch(/^ISP Roraima — /);
    const sess = (await apiOf(page).get('/auth/session')).body;
    ev.push(`OBS tenant card title="${cardTitle}" (role label ${cardTitle.endsWith('— ') ? 'EMPTY' : 'present'}); /auth/session keys=${JSON.stringify(Object.keys(sess ?? {}))} user keys=${JSON.stringify(Object.keys(sess?.user ?? {}))} roles=${JSON.stringify(sess?.user?.roles ?? null)}`);
    for (const nav of ['Dashboard', 'Conversas', 'Tickets', 'Contatos', 'Canais', 'Grupos', 'Pessoas']) await expect(page.getByRole('link', { name: new RegExp(`^${nav}`) }).first(), `menu ${nav}`).toBeVisible();
    await expect(page.getByRole('heading', { name: 'Conversas' }).first()).toBeVisible();
    ev.push(await shot(page, 'tenant-workspace-inbox'));
    await page.goto('/');
    await expect(page.getByText('Dashboard').first()).toBeVisible();
    ev.push(await shot(page, 'tenant-workspace-dashboard'));
  });
  await item('04', 'Caixa unificada', () => page, async (ev) => {
    await page.goto('/inbox');
    await expect(page.getByText('Mariana Costa').first()).toBeVisible({ timeout: 30_000 });
    await expect(page.getByText('Condomínio Sol - Suporte').first()).toBeVisible();
    await expect(page.getByText('Cliente Jornada').first()).toBeVisible();
    await expect(page.getByText('Grupo', { exact: true }).first()).toBeVisible();
    ev.push(await shot(page, 'caixa-unificada-tenant'));
  });
});

test('H05 atendimento privado e H07 seleção de empresa', async ({ browser }) => {
  const agent = await as(browser, 'AGENT1');
  const page = agent.page;
  await item('05', 'Atendimento privado', () => page, async (ev) => {
    await page.goto(`/inbox?conversation_id=${state.conv}`);
    await expect(page.locator('[id^="message-"]').first()).toBeVisible({ timeout: 30_000 });
    await expect(page.getByText('Estou sem internet aqui no mercado').first()).toBeVisible();
    await expect(page.getByText('Mariana Costa').first()).toBeVisible();
    await expect(page.getByText('WhatsApp · +5595991120001').first()).toBeVisible();
    ev.push(await shot(page, 'privado-conversa'));
    // a real reply goes through the real api to the WhatsApp SIMULATOR (never to a provider)
    const before: any[] = await (await fetch(`${env.ctl}/waha/sends`, { method: 'POST', body: '{}' })).json();
    const text = `Olá Mariana, estamos verificando o seu caso (teste HML.01 ${Date.now() % 100000}).`;
    await page.getByPlaceholder(/Escreva (uma|sua) (mensagem|resposta)/).first().fill(text);
    await page.getByRole('button', { name: 'Enviar mensagem' }).click();
    await expect(page.getByText(text).first()).toBeVisible({ timeout: 30_000 });
    const after = await eventually('waha simulator send', async () => (await (await fetch(`${env.ctl}/waha/sends`, { method: 'POST', body: '{}' })).json()) as any[], (s) => s.length > before.length && JSON.stringify(s).includes('teste HML.01'), 30_000);
    expect(JSON.stringify(after.at(-1))).toContain('5595991120001');
    ev.push(await shot(page, 'privado-resposta-enviada-ao-simulador'));
  });
  await item('07', 'Seleção de empresa', () => page, async (ev) => {
    await page.goto(`/inbox?conversation_id=${state.conv}`);
    await expect(page.locator('[id^="message-"]').first()).toBeVisible({ timeout: 30_000 });
    let box = page.locator('[aria-label="Empresa do atendimento"]').first();
    if (!(await box.isVisible().catch(() => false))) {
      const d = page.getByRole('button', { name: 'Abrir detalhes do atendimento' });
      if (await d.isVisible().catch(() => false)) await d.click();
    }
    box = page.locator('[aria-label="Empresa do atendimento"]').first();
    await expect(box).toBeVisible({ timeout: 30_000 });
    await expect(box).toContainText('Mercado Bom Preço');
    ev.push(await shot(page, 'empresa-do-atendimento'));
    // the real picker: open it and list what the contact is linked to
    const picker = box.getByRole('combobox').or(box.getByRole('button')).first();
    await picker.click({ trial: false }).catch(() => {});
    await page.waitForTimeout(600);
    ev.push(await shot(page, 'empresa-seletor-aberto'));
    await page.keyboard.press('Escape');
  });
});

// ---- 6. atendimento em grupo -------------------------------------------------------------------------------------------------------------------------------------------
test('H06 atendimento em grupo', async ({ browser }) => {
  const { page } = await as(browser, 'ADMINA');
  await item('06', 'Atendimento em grupo', () => page, async (ev) => {
    await page.goto(`/inbox?conversation_id=${state.groupConv}`);
    await expect(page.locator('[id^="message-"]').first()).toBeVisible({ timeout: 30_000 });
    await expect(page.getByText('Bom dia, a câmera da portaria parou').first()).toBeVisible();
    await expect(page.getByText('Condomínio Sol - Suporte').first()).toBeVisible();
    ev.push(await shot(page, 'grupo-conversa'));
    await page.goto('/groups');
    await expect(page.getByText('Condomínio Sol - Suporte').first()).toBeVisible({ timeout: 30_000 });
    ev.push(await shot(page, 'grupo-pagina-grupos'));
  });
});

// ---- 3. Workspace Hub (agente do Hub) e operador -----------------------------------------------------------------------------------------------------------------------
test('H03 Workspace Hub (agente) e console do operador', async ({ browser }) => {
  const hub = await as(browser, 'HUBAGENT');
  const page = hub.page;
  await item('03', 'Workspace Hub', () => page, async (ev) => {
    await page.goto('/inbox?visao=todas');
    await expect(page.getByText('Todas as operações').first()).toBeVisible({ timeout: 30_000 });
    await expect(page.getByRole('button', { name: /ISP Roraima/ }).first()).toBeVisible(); // the operations rail (icon-only): one button per operation
    await expect(page.getByRole('combobox').first()).toContainText('ISP Roraima · via Hub E2E');
    ev.push(await shot(page, 'hub-todas-as-operacoes'));
    // the agent works INSIDE the instance: the operations rail > ISP Roraima > the conversation
    await page.goto('/inbox');
    await page.getByRole('button', { name: /ISP Roraima/ }).first().click({ timeout: 30_000 });
    const row = page.getByText('Mariana Costa').first();
    await expect(row).toBeVisible({ timeout: 30_000 });
    ev.push(await shot(page, 'hub-instancia-lista'));
    await row.click();
    await expect(page.locator('[id^="message-"]').first()).toBeVisible({ timeout: 30_000 });
    await expect(page.getByText('Estou sem internet aqui no mercado').first()).toBeVisible();
    ev.push(await shot(page, 'hub-instancia-conversa'));
  });
  const op = await as(browser, 'OPERATOR');
  await item('03b', 'Console do operador do Hub (Acessos)', () => op.page, async (ev) => {
    await op.page.goto('/admin/acessos');
    await expect(op.page.getByText('Hub E2E').first()).toBeVisible({ timeout: 30_000 });
    await expect(op.page.getByText('Agentes e permissões').first()).toBeVisible();
    ev.push(await shot(op.page, 'hub-console-operador-acessos'));
  });
});

test('H04b caixa unificada do Hub (Todas as operações) com a conversa aberta pela lista', async ({ browser }) => {
  const { page } = await as(browser, 'HUBAGENT');
  await item('04b', 'Caixa unificada do Hub: linha rotulada pela operação', () => page, async (ev) => {
    await page.goto('/inbox?visao=todas');
    const row = page.getByRole('button', { name: /Mariana Costa, .*ISP Roraima/ }).first();
    let found = false;
    for (const tab of ['Em andamento', 'Aguardando']) {
      await page.getByRole('tab', { name: tab }).click({ timeout: 30_000 });
      if (await row.waitFor({ timeout: 8_000 }).then(() => true, () => false)) { found = true; break; }
    }
    expect(found, 'Mariana Costa da ISP Roraima na lista unificada do Hub').toBe(true);
    ev.push(await shot(page, 'hub-lista-unificada-linha'));
    await row.click();
    await expect(page.locator('[id^="message-"]').first()).toBeVisible({ timeout: 30_000 });
    ev.push(await shot(page, 'hub-lista-unificada-conversa-aberta'));
  });
});

// ---- 8. Chamados ------------------------------------------------------------------------------------------------------------------------------------------------------
test('H08 chamados (página Tickets e aba Chamados do painel com histórico do CRM simulado)', async ({ browser }) => {
  const { page } = await as(browser, 'ADMINA');
  await item('08', 'Chamados', () => page, async (ev) => {
    await page.goto('/tickets');
    await expect(page.getByRole('heading', { name: 'Tickets' }).first()).toBeVisible({ timeout: 30_000 });
    await expect(page.getByText(`#${state.ticket}`).first()).toBeVisible();
    await expect(page.getByText('2 tickets').first()).toBeVisible();
    ev.push(await shot(page, 'chamados-pagina-tickets'));
    // from the ticket to its conversation
    await page.getByRole('link', { name: /Abrir conversa/ }).or(page.getByRole('button', { name: /Abrir conversa/ })).first().click();
    await expect(page.locator('[id^="message-"]').first()).toBeVisible({ timeout: 30_000 });
    ev.push(await shot(page, 'chamados-abrir-conversa'));
  });
  const agent = await as(browser, 'AGENT1');
  await item('08b', 'Chamados no painel (lista + linha do tempo do CRM)', () => agent.page, async (ev) => {
    await enableCopilotPanel(agent.page);
    await agent.page.goto(`/inbox?conversation_id=${state.conv}`);
    const panel = await openCopilotTab(agent.page, null);
    await agent.page.getByRole('tab', { name: 'Chamados' }).click();
    await expect(panel.getByText(new RegExp(`#?${state.ticket}`)).first()).toBeVisible({ timeout: 30_000 });
    ev.push(await shot(agent.page, 'chamados-painel-lista'));
    await panel.getByText(new RegExp(`#?${state.ticket}`)).first().click();
    await expect(panel.getByText(/Sinal óptico normal/)).toBeVisible({ timeout: 30_000 });
    ev.push(await shot(agent.page, 'chamados-painel-timeline'));
  });
});

// ---- 9/10. Copilot e análise de mídia ---------------------------------------------------------------------------------------------------------------------------------
const answer = (text: string, calls?: { name: string; args: Record<string, unknown> }[]) => (calls ? [{ calls }, { text }] : [{ text }]);
test('H09 Copilot (Gemini FAKE) e H10 análise de mídia', async ({ browser }) => {
  const agent = await as(browser, 'AGENT1');
  const page = agent.page;
  await agent.api.del(`${A}/conversations/${state.conv}/copilot/session`);
  await enableCopilotPanel(page);
  await item('09', 'Copilot', () => page, async (ev) => {
    await page.goto(`/inbox?conversation_id=${state.conv}`);
    await page.locator('[id^="message-"]').first().waitFor({ timeout: 30_000 });
    const panel = await openCopilotTab(page, null);
    await page.getByRole('tab', { name: 'Copiloto' }).click();
    await geminiScript(answer('Resposta do Gemini SIMULADO (HML.01): a cliente está sem internet desde ontem à noite e já reiniciou o roteador duas vezes.'));
    await page.getByLabel('Assistência privada — não vai ao WhatsApp', { exact: true }).fill('Resuma este atendimento');
    await page.getByRole('button', { name: 'Perguntar ao Copiloto' }).click();
    await expect(panel.getByText(/Resposta do Gemini SIMULADO \(HML\.01\)/)).toBeVisible({ timeout: 45_000 });
    const reqs = await geminiRequests();
    expect(reqs.length, 'the simulator received the prompt').toBeGreaterThan(0);
    ev.push(await shot(page, 'copiloto-resposta'));
  });
  await item('10', 'Análise de mídia simulada', () => page, async (ev) => {
    await geminiReset();
    const btn = page.locator(`#message-${state.img}`).getByRole('button', { name: 'Analisar com o Copiloto' });
    if (!(await btn.isVisible({ timeout: 8_000 }).catch(() => false))) { ev.push(await shot(page, 'midia-sem-botao')); return 'NOT SEEDED'; }
    await geminiScript(answer('Análise SIMULADA: roteador com a luz vermelha de alarme acesa (HML.01).', [{ name: 'inspect_media', args: { message_id: `message:${state.img}` } }]));
    await btn.click();
    await expect(page.getByLabel('Arquivos em foco')).toBeVisible();
    ev.push(await shot(page, 'midia-arquivo-em-foco'));
    await page.getByRole('button', { name: 'Perguntar ao Copiloto' }).click();
    await expect(page.getByTestId('copilot-panel').getByText(/Análise SIMULADA: roteador/)).toBeVisible({ timeout: 45_000 });
    ev.push(await shot(page, 'midia-analise'));
  }, () => `a mensagem de imagem ${state.img} não oferece "Analisar com o Copiloto"`);
});

// ---- 11. identidade Graphite Teal --------------------------------------------------------------------------------------------------------------------------------------
test('H11 identidade Graphite Teal: tokens do tema aplicados', async ({ browser }) => {
  const { page } = await as(browser, 'ADMINA');
  await item('11', 'Identidade Graphite Teal', () => page, async (ev) => {
    await page.goto(`/inbox?conversation_id=${state.conv}`); // a screen with the primary action and the contact avatar painted
    await expect(page.locator('[id^="message-"]').first()).toBeVisible({ timeout: 30_000 });
    const css = fs.readFileSync(new URL('../src/design/tokens.css', import.meta.url), 'utf8');
    const root = /:root\s*{([\s\S]*?)\n}/.exec(css)![1];
    const wanted = [...root.matchAll(/(--color-[a-z0-9-]+)\s*:\s*(#[0-9a-fA-F]{3,8});/g)].map((m) => [m[1], m[2].toLowerCase()] as const);
    expect(wanted.length).toBeGreaterThan(40);
    const computed = await page.evaluate((names) => Object.fromEntries(names.map((k) => [k, getComputedStyle(document.documentElement).getPropertyValue(k).trim().toLowerCase()])), wanted.map((w) => w[0]));
    const diff = wanted.filter(([k, v]) => computed[k] !== v).map(([k, v]) => `${k}: tokens.css=${v} live=${computed[k]}`);
    expect(diff, `tokens that differ between src/design/tokens.css and the live page`).toEqual([]);
    const graphite = { '--color-graphite': '#20383e', '--color-accent-primary': '#167e7a', '--color-accent-primary-hover': '#106661', '--color-accent-primary-soft': '#e0f1ef', '--color-canvas': '#f4f7f7', '--color-text-primary': '#23343d' };
    for (const [k, v] of Object.entries(graphite)) expect(computed[k], k).toBe(v);
    // applied, not only declared: the page background is the canvas and the primary action is teal
    const rgb = (h: string) => { const x = h.replace('#', ''); return `rgb(${parseInt(x.slice(0, 2), 16)}, ${parseInt(x.slice(2, 4), 16)}, ${parseInt(x.slice(4, 6), 16)})`; };
    const applied = await page.evaluate(() => {
      const bodyBg = getComputedStyle(document.body).backgroundColor;
      const bgs = [...document.querySelectorAll('*')].map((e) => getComputedStyle(e).backgroundColor);
      const colors = [...document.querySelectorAll('*')].map((e) => getComputedStyle(e).color);
      const count = (arr: string[], v: string) => arr.filter((x) => x === v).length;
      return { bodyBg, teal: count(bgs, 'rgb(22, 126, 122)') + count(colors, 'rgb(22, 126, 122)'), tealSoft: count(bgs, 'rgb(224, 241, 239)'), graphite: count(bgs, 'rgb(32, 56, 62)') + count(colors, 'rgb(32, 56, 62)'), text: count(colors, 'rgb(35, 52, 61)'), fontFamily: getComputedStyle(document.body).fontFamily };
    });
    expect(applied.bodyBg === rgb('#F4F7F7') || applied.bodyBg === 'rgba(0, 0, 0, 0)', `body background ${applied.bodyBg}`).toBe(true);
    expect(applied.teal, 'elements painted with the teal accent #167E7A (background or text)').toBeGreaterThan(0);
    expect(applied.tealSoft, 'elements painted with the soft teal #E0F1EF').toBeGreaterThan(0);
    expect(applied.text, 'text in --color-text-primary').toBeGreaterThan(0);
    fs.writeFileSync(`${OUT}/hml01-tokens.json`, JSON.stringify({ checked: wanted.length, all_match_tokens_css: true, graphite_teal: graphite, applied }, null, 2));
    ev.push(await shot(page, 'identidade-graphite-teal'), 'hml01-tokens.json');
  });
});

// ---- 12. logout --------------------------------------------------------------------------------------------------------------------------------------------------------
test('H12 logout invalida a sessão e a rota protegida volta ao login', async ({ browser }) => {
  const ctx = await newCtx(browser);
  const page = await ctx.newPage();
  watch(page);
  await item('12', 'Logout', () => page, async (ev) => {
    await signIn(page, 'AGENT2');
    const sess = (await ctx.cookies(env.base)).filter((c) => c.httpOnly);
    expect(sess.length, 'a session cookie exists').toBeGreaterThan(0);
    await expect(page.getByRole('button', { name: 'Sair' })).toBeVisible({ timeout: 30_000 });
    const nav: string[] = [];
    page.on('framenavigated', (f) => { if (f === page.mainFrame()) nav.push(redact(f.url())); });
    await page.getByRole('button', { name: 'Sair' }).click();
    // RP-initiated logout without id_token_hint: Keycloak asks the person to confirm ("Você realmente deseja sair?"), then returns to /login
    await page.waitForURL((u) => u.origin === env.kc && u.pathname.includes('/logout'), { timeout: 60_000 });
    expect(new URL(page.url()).searchParams.get('post_logout_redirect_uri')).toBe(`${env.base}/login`);
    await expect(page.getByText('Você realmente deseja sair?')).toBeVisible();
    ev.push(await shot(page, '12-logout-confirmacao-keycloak'));
    // the app session is already revoked server-side: the old cookie replayed in a clean context is refused
    const replay = await browser.newContext({ baseURL: env.base });
    ctxs.push(replay);
    await replay.addCookies(sess);
    expect((await replay.request.get('/api/v1/auth/session', { failOnStatusCode: false })).status(), 'replayed session cookie').toBe(401);
    expect((await apiOf(page).get('/auth/session')).status, 'same browser, cookie cleared').toBe(401);
    await page.locator('#kc-logout').or(page.getByRole('button', { name: 'Sair' })).first().click();
    await page.waitForURL(`${env.base}/login`, { timeout: 60_000 });
    ev.push(await shot(page, '12-logout-volta-ao-login'));
    // the protected route sends the person to the login and Keycloak asks for credentials again: no silent re-login
    await page.goto('/inbox', { waitUntil: 'commit' });
    const sso = page.getByRole('button', { name: 'Continuar com SSO' });
    await expect(sso.or(page.locator('#username'))).toBeVisible({ timeout: 90_000 });
    await expect(page.getByText('Carla Agente')).toHaveCount(0);
    if (await sso.isVisible().catch(() => false)) await sso.evaluate((b: HTMLElement) => b.click());
    await expect(page.locator('#username')).toBeVisible({ timeout: 60_000 });
    ev.push(await shot(page, '12-logout-rota-protegida-pede-login'));
    fs.writeFileSync(`${OUT}/hml01-logout-navigation.json`, JSON.stringify(nav, null, 2));
    ev.push('hml01-logout-navigation.json');
  });
});

// Informational (not a gate): what a person sees who presses "Sair" and does NOT confirm on Keycloak's page, then types a protected URL.
test('H12b observação: sair sem confirmar na página do Keycloak', async ({ browser }) => {
  const ctx = await newCtx(browser);
  const page = await ctx.newPage();
  watch(page);
  await signIn(page, 'ADMINB');
  await page.getByRole('button', { name: 'Sair' }).click();
  await page.waitForURL((u) => u.origin === env.kc, { timeout: 60_000 });
  await page.goto('/inbox', { waitUntil: 'commit' });
  const outcome = await Promise.race([
    page.getByText('Davi').first().waitFor({ timeout: 90_000 }).then(() => 'SILENT_RELOGIN: o SSO do Keycloak continuava ativo e a pessoa voltou autenticada sem digitar credenciais'),
    page.locator('#username').waitFor({ timeout: 90_000 }).then(() => 'CREDENTIALS_ASKED'),
  ]).catch((e) => `UNDETERMINED: ${String(e.message).slice(0, 80)}`);
  const f = await shot(page, '12b-sair-sem-confirmar-rota-protegida');
  results.push({ item: '12b', title: 'Observação: "Sair" sem confirmar no Keycloak', status: 'PASS', evidence: [f], detail: outcome });
});

// ---- 13. nenhum pedido do navegador fora de 127.0.0.1 ------------------------------------------------------------------------------------------------------------------
test('H13 zero requisições do navegador para hosts fora de 127.0.0.1', async () => {
  await new Promise((r) => setTimeout(r, 800));
  const tot = persist();
  const allowed = [env.base, env.kc];
  const odd = Object.keys(tot.origins).filter((o) => !allowed.includes(o));
  results.push({ item: '13', title: 'Zero requisições do navegador fora de 127.0.0.1', status: tot.external.length === 0 && odd.length === 0 && tot.requests > 100 ? 'PASS' : 'FAIL', evidence: ['hml01-network.json'], detail: `${tot.requests} requisições; origens: ${JSON.stringify(tot.origins)}; fora de 127.0.0.1: ${tot.external.length}; websockets: ${tot.websockets.length}` });
  expect(tot.external, 'requests to non-loopback hosts').toEqual([]);
  expect(odd, 'origins other than the web app and the SSO').toEqual([]);
  void setup; void setHubAgentKeys; void person;
});
