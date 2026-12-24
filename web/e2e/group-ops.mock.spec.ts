import { test, expect, Page } from '@playwright/test';

// Group operations F2-UI / F4 (ADR-0062) in a real browser with the API MOCKED (page.route): the built SPA only, never a database, NATS or WAHA.
// Tabs Todos | Individuais | Grupos, server counters, a group without session actions, a group without company, keyboard and narrow screens.
// Every name and number below is a fixture, not real data.

const TENANT = '11111111-1111-1111-1111-111111111111';
const GROUP = 'aaaaaaaa-0000-0000-0000-0000000000g1';
const PRIVATE = 'bbbbbbbb-0000-0000-0000-0000000000p1';
const NOW = '2026-12-20T12:00:00Z';

const CAPS_GROUP = { can_claim: false, can_transfer: false, can_finalize: false, session_lifecycle: false, can_triage: true, erp_enabled: false };
const CAPS_PRIVATE = { can_claim: true, can_transfer: true, can_finalize: true, session_lifecycle: true, can_triage: false, erp_enabled: true };

const group = { id: GROUP, conversation_kind: 'group', group_name: 'Grupo Sem Empresa', contact_name: '', contact_phone: '', status: 'open', created_at: NOW, updated_at: NOW, last_message_at: NOW, last_message_direction: 'inbound', last_message_preview: 'alguém pode me ajudar?', unread_count: 99, unread_capped: true, capabilities: CAPS_GROUP, message_count: 12 };
const individual = { id: PRIVATE, conversation_kind: 'customer_service', contact_id: 'c1', contact_name: 'Maria Souza', contact_phone: '+5511988887777', status: 'open', created_at: NOW, updated_at: NOW, last_message_at: NOW, last_message_direction: 'inbound', last_message_preview: 'preciso de ajuda', unread_count: 2, capabilities: CAPS_PRIVATE };

const COUNTS = { unit: 'distinct_conversations', scope: 'caller_visible_open_conversations', features: { unread: true, reply_obligations: true }, views: { all: { unread_conversations: 2, open_reply_obligation_groups: 1 }, group: { unread_conversations: 1, open_reply_obligation_groups: 1 }, private: { unread_conversations: 1, open_reply_obligation_groups: 0 } } };

async function setup(page: Page, opts: { viewsEnabled?: boolean } = {}) {
  const views: string[] = [];
  const calls: string[] = [];
  const viewsEnabled = opts.viewsEnabled ?? true;
  await page.addInitScript((t) => {
    localStorage.setItem('token', 'mock-token');
    localStorage.setItem('tenantId', t);
    localStorage.setItem('sessionActive', 'true');
    localStorage.setItem('user', JSON.stringify({ id: 'u1', email: 'agent@example.test', name: 'Atendente' }));
    localStorage.setItem('omnira.copilot.size', 'collapsed');
  }, TENANT);
  await page.route('**/api/v1/**', async (route) => {
    const req = route.request();
    const url = new URL(req.url());
    const p = url.pathname.replace('/api/v1/tenants/' + TENANT, '');
    const json = (body: unknown, status = 200) => route.fulfill({ status, contentType: 'application/json', body: JSON.stringify(body) });
    calls.push(`${req.method()} ${p}`);
    if (url.pathname === '/api/v1/tenants') return json([{ id: TENANT, legal_name: 'ISP Teste' }]);
    if (p.endsWith('/events') || p.includes('/presence')) return route.abort();
    if (p.endsWith('/me/access')) return json({ permissions: ['conversation.claim', 'conversation.transfer', 'conversation.finalize', 'service.read', 'service.create', 'ticket.read', 'group.read'], role_key: 'tenant_agent' });
    if (p === '/inbox/conversations') {
      const view = url.searchParams.get('view') ?? '';
      views.push(view);
      const items = !viewsEnabled ? [group, individual] : view === 'group' ? [group] : view === 'private' ? [individual] : [group, individual];
      return json({ items, has_more: false, count: items.length, limit: 100, views_enabled: viewsEnabled });
    }
    if (p === '/inbox/counts') return json(COUNTS);
    if (p === `/inbox/conversations/${GROUP}`) return json(group);
    if (p === `/inbox/conversations/${PRIVATE}`) return json(individual);
    if (p.endsWith(`/${GROUP}/reply-obligations`)) return json({ items: [{ id: 'o1', conversation_id: GROUP, status: 'open', reopen_count: 0, version: 1, created_at: NOW, updated_at: NOW, note: 'Cliente pediu retorno' }] });
    if (p.endsWith('/read')) return json({ conversation_id: GROUP, last_read_message_id: 'm1', last_read_at: NOW, advanced: true });
    if (p.endsWith('/messages')) return json({ items: [{ id: 'm1', conversation_id: p.includes(GROUP) ? GROUP : PRIVATE, direction: 'inbound', message_type: 'text', body: 'alguém pode me ajudar?', status: 'received', created_at: NOW, author_name: 'Rafael' }], has_more: false });
    if (p.endsWith('/ticket')) return json({ local_ticket_id: 'lt-1', linked: false });
    if (p.endsWith('/service-session')) return json({ error: 'none' }, 404);
    if (p.endsWith('/crm/companies') || p.endsWith('/topics') || p.endsWith('/ambiguities')) return json({ items: [] });
    return json({ error: 'not mocked' }, 404);
  });
  return { views, calls };
}

test('as abas mandam a view, mostram contadores do servidor e andam pelo teclado', async ({ page }) => {
  const { views } = await setup(page);
  await page.goto('/inbox');
  const tablist = page.getByRole('tablist', { name: 'Tipo de conversa' });
  await expect(tablist).toBeVisible();
  await expect(tablist.getByRole('tab', { name: /Todos/ })).toHaveAttribute('aria-selected', 'true');
  await expect(tablist.getByRole('tab', { name: /Grupos/ })).toHaveAccessibleName(/1 conversa com novidade/);
  // unread badge on the group row: text "99+", not only a color
  await expect(page.getByLabel('Mais de 99 mensagens não lidas')).toHaveText('99+');
  // keyboard: arrows move the selection and the list is read again with the new view
  await tablist.getByRole('tab', { name: /Todos/ }).focus();
  await page.keyboard.press('ArrowRight');
  await expect(tablist.getByRole('tab', { name: /Individuais/ })).toHaveAttribute('aria-selected', 'true');
  await expect(tablist.getByRole('tab', { name: /Individuais/ })).toBeFocused();
  await expect(page.getByText('Maria Souza').first()).toBeVisible();
  await expect(page.getByRole('listitem').filter({ hasText: 'Grupo Sem Empresa' })).toHaveCount(0);
  await page.keyboard.press('End');
  await expect(tablist.getByRole('tab', { name: /Grupos/ })).toHaveAttribute('aria-selected', 'true');
  await expect(page.getByRole('listitem').filter({ hasText: 'Grupo Sem Empresa' })).toHaveCount(1);
  expect(views).toContain('private');
  expect(views).toContain('group');
});

test('grupo sem política de sessão: sem Assumir/Transferir/Finalizar, empresa ausente e ERP explicado', async ({ page }) => {
  await setup(page);
  await page.goto('/inbox');
  await page.getByRole('tab', { name: /Grupos/ }).click();
  await page.getByText('Grupo Sem Empresa').first().click();
  await expect(page.getByText('Grupo monitorado').first()).toBeVisible();
  await expect(page.getByText('Sem empresa vinculada').first()).toBeVisible();
  await expect(page.getByText(/ainda não está vinculado a uma empresa/)).toBeVisible();
  await expect(page.getByRole('button', { name: 'Assumir', exact: true })).toHaveCount(0);
  await expect(page.getByRole('button', { name: 'Transferir', exact: true })).toHaveCount(0);
  await expect(page.getByRole('button', { name: /Finalizar/ })).toHaveCount(0);
  await expect(page.getByText('Aguardando resposta').first()).toBeVisible();
  await expect(page.getByRole('button', { name: 'Resolver resposta pendente' })).toBeVisible();
  await expect(page.getByRole('button', { name: /Marcar: precisa de resposta/ })).toBeVisible();
});

test('conversa individual mantém as ações de atendimento', async ({ page }) => {
  await setup(page);
  await page.goto('/inbox');
  await page.getByRole('tab', { name: /Individuais/ }).click();
  await page.getByText('Maria Souza').first().click();
  const region = page.getByRole('region', { name: 'Atendimento', exact: true });
  await expect(region.getByRole('button', { name: 'Transferir', exact: true })).toBeVisible();
  await expect(region.getByRole('button', { name: 'Finalizar atendimento' })).toBeVisible();
});

test('com as visões desligadas a tela fica como antes: sem abas e sem view na requisição', async ({ page }) => {
  const { views } = await setup(page, { viewsEnabled: false });
  await page.goto('/inbox');
  await expect(page.getByText('Maria Souza').first()).toBeVisible();
  await expect(page.getByRole('tablist', { name: 'Tipo de conversa' })).toHaveCount(0);
  await expect(page.getByLabel(/não lidas/)).toHaveCount(0);
  expect(views.every((v) => v === '')).toBe(true);
});

test('celular: abas na coluna única, sem rolagem horizontal', async ({ page }) => {
  await page.setViewportSize({ width: 390, height: 800 });
  await setup(page);
  await page.goto('/inbox');
  // on a phone the conversation opens over the list: go back to it
  await page.getByRole('button', { name: 'Voltar' }).click();
  await expect(page.getByRole('tablist', { name: 'Tipo de conversa' })).toBeVisible();
  const overflow = await page.evaluate(() => document.documentElement.scrollWidth > document.documentElement.clientWidth);
  expect(overflow).toBe(false);
});
