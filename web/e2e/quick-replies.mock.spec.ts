import { test, expect, Page, Route } from '@playwright/test';

// Respostas rápidas (migration 000228) num navegador real com a API MOCKADA: o administrador cadastra em Configurações e o atendente usa "/" no campo de
// resposta. O isolamento por empresa, fila e Hub é provado pelos testes Go contra PostgreSQL real; aqui se confere o que a pessoa vê e o que é enviado.

const TENANT = '11111111-1111-1111-1111-111111111111';
const CONV = 'd0d0d0d0-0000-0000-0000-0000000000b1';
const QUEUE = 'q0q0q0q0-0000-0000-0000-0000000000f1';
const now = '2026-12-08T12:00:00Z';

function api(page: Page, permissions: string[]) {
  const state = {
    replies: [
      { id: 'r1', shortcut: 'ola', title: 'Saudação', body: 'Olá {nome_cliente}, aqui é {nome_agente}. Como posso ajudar?', queue_id: null, active: true, updated_at: now },
      { id: 'r2', shortcut: 'boleto', title: '2ª via', body: 'Segue o link da 2ª via do boleto.', queue_id: QUEUE, queue_name: 'Financeiro', active: true, updated_at: now },
    ] as Record<string, unknown>[],
    listQueries: [] as string[],
    posts: [] as { path: string; body: any }[],
  };
  const json = (route: Route, body: unknown, status = 200) => route.fulfill({ status, contentType: 'application/json', body: JSON.stringify(body) });
  const conversation = { id: CONV, contact_name: 'Maria Souza', contact_phone: '+5511988887777', status: 'open', created_at: now, updated_at: now, last_message_at: now,
    last_message_direction: 'inbound', last_message_preview: 'oi', assigned_to_user_id: 'u1', contact_kind: 'customer', conversation_kind: 'customer_service', message_count: 1, queue_id: QUEUE };
  return {
    state,
    install: async () => {
      await page.addInitScript(([t]) => {
        localStorage.setItem('token', 'mock-token');
        localStorage.setItem('tenantId', t);
        localStorage.setItem('sessionActive', 'true');
        localStorage.setItem('user', JSON.stringify({ id: 'u1', email: 'ana@example.test', name: 'Ana' }));
      }, [TENANT]);
      await page.route('**/api/v1/**', async (route) => {
        const req = route.request();
        const url = new URL(req.url());
        const p = url.pathname.replace('/api/v1/tenants/' + TENANT, '');
        const m = req.method();
        if (url.pathname === '/api/v1/tenants') return json(route, [{ id: TENANT, legal_name: 'ISP Teste' }]);
        // the workspace's own bootstrap: without these the shell keeps re-navigating and the typed text is lost (not part of this feature)
        if (url.pathname === '/api/v1/me/operations') return json(route, [{ key: 'm:' + TENANT, tenant_id: TENANT, tenant_name: 'ISP Teste', acting: 'member' }]);
        if (url.pathname === '/api/v1/hubs') return json(route, { items: [] });
        if (p.endsWith('/events') || p.includes('/presence')) return route.abort();
        if (p.endsWith('/me/access')) return json(route, { permissions, role_key: 'x' });
        if (p === '/quick-replies' && m === 'GET') {
          state.listQueries.push(url.search);
          const queue = url.searchParams.get('queue_id');
          const all = url.searchParams.get('include_inactive') === 'true';
          const items = state.replies.filter((r) => (all || r.active) && (!queue || r.queue_id === null || r.queue_id === queue));
          return json(route, { items });
        }
        if (p === '/quick-replies' && m === 'POST') {
          const body = JSON.parse(req.postData() ?? '{}');
          state.posts.push({ path: p, body });
          const created = { id: 'r' + (state.replies.length + 1), active: true, updated_at: now, queue_name: body.queue_id ? 'Financeiro' : undefined, ...body };
          state.replies.push(created);
          return json(route, created, 201);
        }
        if (p === '/inbox/queue-options') return json(route, { items: [{ id: QUEUE, name: 'Financeiro', mode: 'manual', is_default: false }] });
        if (m === 'GET' && p === '/inbox/conversations') return json(route, { items: [conversation], has_more: false });
        if (m === 'GET' && p === `/inbox/conversations/${CONV}`) return json(route, conversation);
        if (m === 'GET' && p === `/inbox/conversations/${CONV}/messages`) {
          return json(route, { items: [{ id: 'm1', conversation_id: CONV, direction: 'inbound', message_type: 'text', body: 'oi', status: 'received', created_at: now }], has_more: false });
        }
        if (m === 'POST' && p === `/inbox/conversations/${CONV}/messages`) {
          const body = JSON.parse(req.postData() ?? '{}');
          state.posts.push({ path: p, body });
          return json(route, { id: 'm2', conversation_id: CONV, direction: 'outbound', body: body.text, status: 'queued', created_at: now }, 202);
        }
        if (p.endsWith('/settings/inbox')) return json(route, { wait_warn_minutes: 30, wait_danger_minutes: 120 });
        if (p.endsWith('/topics') || p.endsWith('/ambiguities') || p.endsWith('/crm/companies')) return json(route, { items: [] });
        return json(route, { error: 'not mocked' }, 404);
      });
    },
  };
}

test.describe('Respostas rápidas', () => {
  test('o administrador cadastra uma resposta da fila em Configurações', async ({ page }) => {
    const a = api(page, ['tenant.read', 'tenant.manage']);
    await a.install();
    await page.goto('/settings/quick-replies');
    await expect(page.getByRole('heading', { name: 'Respostas rápidas' })).toBeVisible({ timeout: 15_000 });
    await expect(page.getByText('/boleto')).toBeVisible();
    await page.getByRole('button', { name: '+ Nova resposta' }).click();
    const dialog = page.getByRole('dialog');
    await dialog.getByLabel('Atalho').fill('/Reinicie');
    await dialog.getByLabel('Título').fill('Reiniciar roteador');
    await dialog.getByLabel('Texto').fill('Desligue o roteador por 30 segundos, {nome_cliente}.');
    await dialog.getByLabel('Onde aparece').selectOption(QUEUE);
    await dialog.getByRole('button', { name: 'Criar resposta' }).click();
    await expect(dialog).toBeHidden();
    await expect(page.getByText('/reinicie', { exact: true })).toBeVisible();
    expect(a.state.posts).toEqual([
      { path: '/quick-replies', body: { shortcut: 'reinicie', title: 'Reiniciar roteador', body: 'Desligue o roteador por 30 segundos, {nome_cliente}.', queue_id: QUEUE } },
    ]);
  });

  test('o atendente digita "/" no campo, escolhe com o teclado, revisa e só então envia', async ({ page }) => {
    const a = api(page, ['conversation.claim']);
    await a.install();
    await page.goto('/inbox');
    await page.getByText('Maria Souza').first().click();
    const navigations: string[] = [];
    page.on('framenavigated', (f) => { if (f === page.mainFrame()) navigations.push(f.url()); });
    const box = page.getByPlaceholder('Escreva uma resposta...');
    await expect(box).toBeVisible({ timeout: 15_000 });
    await box.pressSequentially('/');
    const list = page.getByRole('listbox', { name: 'Respostas rápidas' });
    await expect(list.getByRole('option')).toHaveCount(2);
    await box.pressSequentially('ola');
    await expect(list.getByRole('option')).toHaveCount(1);
    await box.press('Enter');
    await expect(box).toHaveValue('Olá Maria Souza, aqui é Ana. Como posso ajudar?');
    await expect(list).toBeHidden();
    expect(a.state.posts).toEqual([]); // inserting never sends
    expect(a.state.listQueries.some((q) => q.includes(`queue_id=${QUEUE}`))).toBe(true); // the conversation's queue
    await box.press('Enter');
    await expect.poll(() => a.state.posts.length).toBe(1);
    expect(a.state.posts[0].body.text).toBe('Olá Maria Souza, aqui é Ana. Como posso ajudar?');
    expect(navigations).toEqual([]); // the whole flow happened on one page load
  });
});
