import { test, expect, Page, Route } from '@playwright/test';

// Hub (visão de texto de UMA instância alcançada pelo Hub sem o contexto completo; leitura, e assumir/responder só com permissão; W5/W6 aposentou
// a caixa agregada "Todas") em um navegador real, com a API mockada. O backend do Hub é coberto por testes Go
// contra PostgreSQL real (RLS, HTTP, projetor); aqui se confere a tela: entrada no menu, lista com o nome da instância, abertura
// somente leitura, ausência de composer e de pedidos de mídia, e o comportamento no celular.

const TENANT = '11111111-1111-1111-1111-111111111111';
const HUB = '99999999-0000-0000-0000-000000000001';
const now = new Date().toISOString();
const item = (n: number, tenant: string, tenantName: string, over: Record<string, unknown> = {}) => ({
  id: `aaaaaaaa-0000-0000-0000-00000000000${n}`, tenant_id: tenant, tenant_name: tenantName, conversation_id: `cccccccc-0000-0000-0000-00000000000${n}`,
  customer_name: ['José Carlos', 'Maria Souza', 'Ana Lima'][n - 1], channel: 'whatsapp', status: 'open', priority: 'normal', unread_count: n === 1 ? 2 : 0, last_activity_at: now, ...over,
});
const ITEMS = [
  item(1, 'tenant-a', 'ISP Roraima'),
  item(2, 'tenant-b', 'NorteNet', { priority: 'high' }),
  item(3, 'tenant-a', 'ISP Roraima', { status: 'closed' }),
];

async function install(page: Page, opts: { hubs?: unknown; canReply?: boolean; writes?: { path: string; body: any; key?: string }[]; revoked?: { tenant: string }; fullContext?: string[]; delegated?: { calls: { path: string; acting: string | undefined; method: string; key?: string }[]; denyTenant?: boolean } } = {}) {
  const seen: string[] = [];
  let assignment: 'none' | 'me' = 'none';
  const json = (route: Route, body: unknown, status = 200) => route.fulfill({ status, contentType: 'application/json', body: JSON.stringify(body) });
  await page.addInitScript(([t]) => {
    localStorage.setItem('token', 'mock-token');
    // only the FIRST page load seeds the session tenant: a later full navigation (switching instance) must keep what the app stored
    if (!localStorage.getItem('tenantId')) localStorage.setItem('tenantId', t);
    localStorage.setItem('sessionActive', 'true');
    localStorage.setItem('user', JSON.stringify({ id: 'u1', email: 'maria@k3g.example', name: 'Maria' }));
  }, [TENANT]);
  await page.route('**/api/v1/**', async (route) => {
    const url = new URL(route.request().url());
    const p = url.pathname.replace('/api/v1', '');
    seen.push(p);
    if (p.endsWith('/events') || p.includes('/presence')) return route.abort();
    if (p === '/hubs') return opts.hubs === 404 ? json(route, {}, 404) : json(route, { items: opts.hubs ?? [{ id: HUB, name: 'K3G Service Desk', role: 'hub_agent' }] });
    if (p === `/hubs/${HUB}/inbox`) {
      // `revoked.tenant` is read at request time: the test flips it while the page is open (the Hub ends that access)
      const visible = ITEMS.filter((i) => i.tenant_id !== opts.revoked?.tenant);
      // the server narrows by the instances asked for; the offered companies are always the whole authorized set
      const asked = (url.searchParams.get('companies') ?? '').split(',').filter(Boolean);
      const shown = asked.length ? visible.filter((i) => asked.includes(i.tenant_id)) : visible;
      const companies = [...new Map(visible.map((i) => [i.tenant_id, { id: i.tenant_id, name: i.tenant_name, full_context: !!opts.fullContext?.includes(i.tenant_id) }])).values()];
      return json(route, { items: shown, companies, has_more: false, count: shown.length, limit: 30 });
    }
    const w = p.match(new RegExp(`^/hubs/${HUB}/inbox/([^/]+)/(claim|messages)$`));
    if (w && route.request().method() === 'POST') {
      const body = route.request().postDataJSON();
      opts.writes?.push({ path: p, body, key: route.request().headers()['idempotency-key'] });
      const it = ITEMS.find((i) => i.id === w[1]);
      if (!it) return json(route, {}, 404);
      if (w[2] === 'claim') {
        assignment = 'me';
        return json(route, { item_id: it.id, conversation_id: it.conversation_id, changed: true, tenant: { id: it.tenant_id, name: it.tenant_name } });
      }
      return route.fulfill({ status: 202, contentType: 'application/json', body: JSON.stringify({ id: 'out-1', conversation_id: it.conversation_id, status: 'queued', tenant: { id: it.tenant_id, name: it.tenant_name } }) });
    }
    const m = p.match(new RegExp(`^/hubs/${HUB}/inbox/(.+)$`));
    if (m) {
      const it = ITEMS.find((i) => i.id === m[1]);
      if (!it) return json(route, {}, 404);
      return json(route, {
        item: it, tenant: { id: it.tenant_id, name: it.tenant_name }, access: { source: 'hub', can_reply: !!opts.canReply },
        conversation: { id: it.conversation_id, status: it.status, created_at: now, assignment },
        messages: [
          { id: 'm1', direction: 'inbound', message_type: 'text', body: 'Estou sem internet desde ontem à noite', status: 'received', created_at: now },
          { id: 'm2', direction: 'outbound', message_type: 'text', body: 'Já estamos verificando a sua conexão', status: 'sent', created_at: now },
          { id: 'm3', direction: 'inbound', message_type: 'image', body: '', status: 'received', created_at: now },
        ],
      });
    }
    // delegated serving (ADR-0040): the SAME tenant routes, answered for an agent who has no membership there, with the acting header declared
    if (opts.delegated) {
      const dm = p.match(/^\/tenants\/(tenant-[ab])\/(.*)$/);
      const media = p.match(/^\/hubs\/([^/]+)\/serve\/(tenant-[ab])\/messages\/([^/]+)\/media$/);
      if (dm || media) {
        const acting = route.request().headers()['x-omnira-acting-as'];
        opts.delegated.calls.push({ path: p, acting, method: route.request().method(), key: route.request().headers()['idempotency-key'] });
        if (opts.delegated.denyTenant) return route.fulfill({ status: 404, body: 'not found' });
        if (media) {
          const png = Buffer.from('iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mNk+M9QDwADhgGAWjR9awAAAABJRU5ErkJggg==', 'base64');
          return route.fulfill({ status: 200, contentType: 'image/png', body: png });
        }
        const sub = dm![2];
        const conv = { id: 'cccccccc-0000-0000-0000-000000000002', contact_name: 'Maria Souza', contact_phone: '+5592999990002', status: 'open', contact_id: 'k-2', message_count: 3, updated_at: now, last_message_at: now, last_message_direction: 'inbound', last_message_preview: 'Foto da instalação', waiting_since: now };
        if (sub === 'inbox/conversations') return json(route, { items: [conv], has_more: false });
        if (sub.startsWith('inbox/conversations/') && sub.endsWith('/messages') && route.request().method() === 'GET') {
          return json(route, { items: [
            { id: 'm1', direction: 'inbound', message_type: 'text', body: 'Estou sem internet desde ontem à noite', status: 'received', created_at: now },
            { id: 'm-img', direction: 'inbound', message_type: 'image', body: '', status: 'received', created_at: now, mime_type: 'image/png', media_status: 'clean', size_bytes: 70 },
          ], has_more: false });
        }
        if (sub.endsWith('/messages') && route.request().method() === 'POST') return route.fulfill({ status: 202, contentType: 'application/json', body: JSON.stringify({ id: 'out-1', conversation_id: conv.id, direction: 'outbound', body: 'ok', status: 'queued', created_at: now }) });
        if (sub.endsWith('/assign')) return json(route, { conversation_id: conv.id, changed: true });
        if (sub.startsWith('inbox/conversations/')) return json(route, conv);
        if (sub === 'contacts/k-2') return json(route, { id: 'k-2', display_name: 'Maria Souza', whatsapp_name: 'Maria S', phone_e164: '+5592999990002', kind: 'customer', channels: ['whatsapp'], open_conversation_count: 1 });
        return json(route, {}, 404);
      }
    }
    if (p === '/tenants') return json(route, [{ id: TENANT, legal_name: 'K3G' }]);
    if (p.endsWith('/me/access')) return json(route, { permissions: [], role_key: 'tenant_agent' });
    return json(route, {}, 404);
  });
  return seen;
}

test('Conversas: uma aba por instância, sem "Todas" nem item "Hub" no menu; a instância só do Hub abre a visão de texto dela, somente leitura', async ({ page }, info) => {
  const seen = await install(page);
  await page.goto('/');
  await expect(page.getByRole('link', { name: 'Hub', exact: true })).toHaveCount(0);
  await page.getByRole('link', { name: 'Conversas' }).first().click();
  await expect(page).toHaveURL(/\/inbox$/);
  const bar = page.getByRole('tablist', { name: 'Instâncias' });
  await expect(bar.getByRole('tab')).toHaveText(['K3G', 'ISP Roraima', 'NorteNet']);
  await expect(page.getByRole('button', { name: 'Filtrar por instância' })).toHaveCount(0);

  await bar.getByRole('tab', { name: 'ISP Roraima' }).click();
  const list = page.getByRole('list', { name: 'Conversas do Hub' });
  await expect(list.getByText('José Carlos')).toBeVisible();
  await expect(list.getByText('Finalizado')).toBeVisible();
  await expect(list.getByText('Maria Souza')).toHaveCount(0); // a NorteNet não está nesta aba
  await expect(list.getByRole('img', { name: 'WhatsApp' }).first()).toBeVisible();

  await bar.getByRole('tab', { name: 'NorteNet' }).click();
  await expect(list.getByText('Alta')).toBeVisible();

  await list.getByText('Maria Souza').click();
  const header = page.getByRole('heading', { name: 'Maria Souza' }).locator('xpath=ancestor::header');
  await expect(header).toContainText('NorteNet');
  await expect(page.getByText('Estou sem internet desde ontem à noite')).toBeVisible();
  await expect(page.getByText('Imagem (não exibido no Hub)')).toBeVisible();
  await expect(page.getByRole('note').filter({ hasText: 'Somente leitura' })).toBeVisible();
  await expect(page.getByRole('textbox')).toHaveCount(0);
  await page.screenshot({ path: info.outputPath('hub-desktop.png'), fullPage: false });

  expect(seen.filter((p) => p.includes('/media') || p.startsWith('/tenants/'))).toEqual(expect.not.arrayContaining(['/media']));
  expect(seen.some((p) => p.includes('/media'))).toBe(false);
});

test('sem Hub no servidor (404) o endereço antigo /hub leva a Conversas, que continua funcionando', async ({ page }) => {
  await install(page, { hubs: 404 });
  await page.goto('/');
  await expect(page.getByRole('link', { name: 'Conversas' }).first()).toBeVisible();
  await expect(page.getByRole('link', { name: 'Hub', exact: true })).toHaveCount(0);
  await page.goto('/inbox');
  await expect(page).toHaveURL(/\/inbox$/);
});

test('no celular: lista, depois só a conversa, com voltar', async ({ page }, info) => {
  await page.setViewportSize({ width: 390, height: 844 });
  await install(page);
  await page.goto('/inbox?instancia=tenant-a');
  const list = page.getByRole('list', { name: 'Conversas do Hub' });
  await expect(list.getByText('Ana Lima')).toBeVisible();
  await page.screenshot({ path: info.outputPath('hub-mobile-list.png') });
  await expect(page.getByRole('navigation', { name: 'Navegação principal' }).getByRole('link', { name: 'Hub', exact: true })).toHaveCount(0);
  await list.getByText('José Carlos').click();
  await expect(page.getByText('Estou sem internet desde ontem à noite')).toBeVisible();
  await expect(list).toHaveCount(0);
  await page.screenshot({ path: info.outputPath('hub-mobile-detail.png') });
  await page.getByRole('button', { name: 'Voltar para a lista' }).click();
  await expect(page.getByRole('list', { name: 'Conversas do Hub' })).toBeVisible();
});

test('com permissão de resposta: assumir, ver "Respondendo como" e enviar com a instância da conversa', async ({ page }, info) => {
  const writes: { path: string; body: any; key?: string }[] = [];
  await install(page, { canReply: true, writes });
  await page.goto('/inbox?instancia=tenant-b');
  const list = page.getByRole('list', { name: 'Conversas do Hub' });
  await list.getByText('Maria Souza').click();
  await expect(page.getByText('Assuma a conversa para responder como NorteNet.')).toBeVisible();
  await expect(page.getByRole('textbox')).toHaveCount(0);

  await page.getByRole('button', { name: 'Assumir' }).click();
  await expect(page.getByText('Respondendo como NorteNet')).toBeVisible();
  await page.getByRole('textbox').fill('Olá Maria, já estamos verificando');
  await page.getByRole('button', { name: 'Enviar mensagem' }).click();
  await expect.poll(() => writes.length).toBe(2);
  await page.screenshot({ path: info.outputPath('hub-reply.png') });

  expect(writes[0].path).toMatch(/\/claim$/);
  expect(writes[0].body).toEqual({ expected_tenant_id: 'tenant-b' });
  expect(writes[1].path).toMatch(/\/messages$/);
  expect(writes[1].body).toEqual({ expected_tenant_id: 'tenant-b', text: 'Olá Maria, já estamos verificando' });
  expect(writes[1].key).toBeTruthy();
});

test('somente leitura: nenhum botão de assumir nem caixa de texto', async ({ page }) => {
  const writes: { path: string; body: any }[] = [];
  await install(page, { canReply: false, writes });
  await page.goto('/inbox?instancia=tenant-b');
  await page.getByRole('list', { name: 'Conversas do Hub' }).getByText('Maria Souza').click();
  await expect(page.getByRole('note').filter({ hasText: 'Somente leitura' })).toBeVisible();
  await expect(page.getByRole('button', { name: 'Assumir' })).toHaveCount(0);
  await expect(page.getByRole('textbox')).toHaveCount(0);
  expect(writes).toEqual([]);
});

test('abas por instância: uma aba por instância (sem "Todas"), e a perda de acesso com a tela aberta borra a aba e some da barra', async ({ page }, info) => {
  const opts = { revoked: { tenant: '' } };
  await page.clock.install();
  await install(page, opts);
  await page.goto('/inbox');
  const bar = page.getByRole('tablist', { name: 'Instâncias' });
  await expect(bar.getByRole('tab')).toHaveText(['K3G', 'ISP Roraima', 'NorteNet']);
  await expect(bar.getByRole('tab', { name: 'K3G' })).toHaveAttribute('aria-selected', 'true');

  // a instância que a pessoa só alcança pelo Hub abre a visão de texto dela, com o aviso, sem o filtro de empresas
  await bar.getByRole('tab', { name: 'NorteNet' }).click();
  await expect(page).toHaveURL(/instancia=tenant-b/);
  await expect(bar.getByRole('tab', { name: 'NorteNet' })).toHaveAttribute('aria-selected', 'true');
  await expect(bar.getByRole('tab', { name: 'K3G' })).toHaveAttribute('aria-selected', 'false');
  await expect(page.getByRole('note').first()).toContainText('Mídia, dados do cliente e chamado no ERP chegam na próxima etapa');
  const list = page.getByRole('list', { name: 'Conversas do Hub' });
  await expect(list.getByText('Maria Souza')).toBeVisible();
  await expect(list.getByText('José Carlos')).toHaveCount(0);
  await expect(page.getByRole('button', { name: 'Filtrar por instância' })).toHaveCount(0);
  await page.mouse.move(700, 500); // out of the bar, so no hover state in the picture
  await page.waitForTimeout(400); // colour transition
  await page.screenshot({ path: info.outputPath('hub-abas.png') });

  // o Hub encerra o acesso a NorteNet: na próxima leitura periódica a aba vira o aviso e nada da instância fica na tela
  opts.revoked.tenant = 'tenant-b';
  await page.clock.fastForward(16_000);
  const alert = page.getByRole('alert');
  await expect(alert).toContainText('Você não tem mais acesso a esta instância');
  await expect(page.getByText('Maria Souza')).toHaveCount(0);
  await expect(bar.getByRole('tab', { name: 'NorteNet' })).toHaveCount(0);
  await page.screenshot({ path: info.outputPath('hub-abas-acesso-perdido.png') });
});

test('NorteNet com contexto completo: a MESMA caixa da instância, agindo como agente do Hub (cabeçalho, mídia pelo caminho do Hub, menu reduzido) e a perda de acesso', async ({ page }, info) => {
  const delegated = { calls: [] as { path: string; acting: string | undefined; method: string; key?: string }[] };
  const opts = { revoked: { tenant: '' }, fullContext: ['tenant-b'], delegated };
  await page.setViewportSize({ width: 1600, height: 900 }); // three panes: the details card is a column from 1440px
  await page.clock.install();
  await install(page, opts);
  await page.goto('/inbox');
  const bar = page.getByRole('tablist', { name: 'Instâncias' });
  await expect(bar.getByRole('tab', { name: 'NorteNet' })).toBeVisible();

  // entra no contexto delegado (navegação completa para a instância, marcada como "agindo pelo Hub")
  await bar.getByRole('tab', { name: 'NorteNet' }).click();
  await expect(page).toHaveURL(/instancia=tenant-b/);
  await expect.poll(() => page.evaluate(() => localStorage.getItem('actingHub'))).toBe(HUB);
  await expect.poll(() => page.evaluate(() => localStorage.getItem('tenantId'))).toBe('tenant-b');

  // a caixa completa da instância (a lista, o chat, a mídia e o cartão do contato), não a visão de texto do Hub
  await expect(page.getByText('Foto da instalação')).toBeVisible();
  await page.getByText('Foto da instalação').click();
  await expect(page.getByText('Estou sem internet desde ontem à noite')).toBeVisible();
  const img = page.getByRole('img', { name: 'Imagem recebida' });
  await expect(img).toBeVisible();
  await expect.poll(() => img.evaluate((el: HTMLImageElement) => el.naturalWidth)).toBeGreaterThan(0);
  expect(await img.getAttribute('src')).toBe(`/api/v1/hubs/${HUB}/serve/tenant-b/messages/m-img/media`);
  const card = page.getByRole('complementary', { name: 'Detalhes do atendimento' });
  await expect(card).toContainText('Maria Souza');
  await expect(card).toContainText('Cliente');
  // O aviso "… chegam na próxima etapa" saiu em aafaa958 (ADR-0040 fase 04a), quando classificar/editar o contato, chamado, notas e
  // histórico passaram a existir no contexto delegado. O equivalente atual: o cartão diz por qual Hub se atende e declara o que NÃO
  // está liberado para este acesso (sem attendance.history no grant deste mock).
  await expect(card).toContainText('Atendendo NorteNet pelo Hub');
  await expect(card.getByRole('note')).toHaveText('O histórico dos atendimentos anteriores não está liberado para você nesta empresa.');
  await expect(page.getByText('Respondendo como')).toHaveCount(0); // não é a visão de texto do Hub

  // o menu lateral só tem as conversas e nomeia a instância; nenhum seletor de instância
  const nav = page.getByRole('navigation').first();
  await expect(nav.getByRole('link', { name: 'Conversas' })).toBeVisible();
  for (const hidden of ['Tickets', 'Contatos', 'Canais', 'Pessoas', 'Configurações']) await expect(nav.getByRole('link', { name: hidden })).toHaveCount(0);
  await expect(page.getByText('Atendendo pelo Hub').first()).toBeVisible();
  await expect(page.getByLabel('Trocar de instância')).toHaveCount(0);
  await page.screenshot({ path: info.outputPath('hub-delegado.png') });

  // todo pedido da instância declarou o contexto; a mídia vai pelo caminho do Hub (um <img> não envia cabeçalho)
  const tenantCalls = delegated.calls.filter((c) => c.path.startsWith('/tenants/'));
  expect(tenantCalls.length).toBeGreaterThan(2);
  expect(tenantCalls.every((c) => c.acting === `hub:${HUB}`)).toBe(true);
  expect(delegated.calls.some((c) => c.path === `/hubs/${HUB}/serve/tenant-b/messages/m-img/media`)).toBe(true);
  // nenhuma chamada a rotas que não fazem parte do contexto delegado (realtime, linhas de canal, painel de contexto completo...)
  expect(tenantCalls.some((c) => /\/events$|\/topics|\/tickets|\/notes/.test(c.path))).toBe(false);

  // responder: a mesma rota da instância, com o cabeçalho e a Idempotency-Key
  await page.getByRole('button', { name: 'Assumir' }).first().click();
  await expect.poll(() => delegated.calls.some((c) => c.path.endsWith('/assign') && c.method === 'POST')).toBe(true);

  // o Hub encerra o acesso: na próxima leitura periódica a tela vira o aviso e nada da instância fica nela
  opts.revoked.tenant = 'tenant-b';
  opts.delegated.denyTenant = true;
  await page.clock.fastForward(16_000);
  await expect(page.getByRole('alert')).toContainText('Você não tem mais acesso a esta instância');
  await expect(page.getByText('Estou sem internet desde ontem à noite')).toHaveCount(0);
});
