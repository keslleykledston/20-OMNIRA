import { test, expect, Page, Route } from '@playwright/test';

// Workspace operations panel (W3/W4, docs/product/PRODUCT-RECOVERY.md §5.1) in a real browser, API mocked. The authorization is proven by Go tests
// against real PostgreSQL (internal/hub/adapters workspace_fanout + operations); here: the screen, the acting value of EVERY request, and the
// switch while lists are still loading.

const A = 'aaaaaaaa-0000-0000-0000-00000000000a'; // own instance (member)
const B = 'bbbbbbbb-0000-0000-0000-00000000000b'; // served through the hub
const HUB = '99999999-0000-0000-0000-000000000001';
const now = new Date().toISOString();
const conv = (id: string, name: string, extra: Record<string, unknown> = {}) => ({
  id, contact_name: name, contact_phone: '+5592999990001', status: 'open', updated_at: now, last_message_at: now,
  last_message_direction: 'inbound', last_message_preview: `mensagem de ${name}`, waiting_since: now, ...extra,
});
const A1 = 'a1a1a1a1-0000-0000-0000-000000000001';
const AMAIN = 'a2a2a2a2-0000-0000-0000-000000000002';
const B1 = 'b1b1b1b1-0000-0000-0000-000000000001';
const GB = 'b9b9b9b9-0000-0000-0000-000000000009';

type Seen = { path: string; acting?: string; query: string };

async function install(page: Page, opts: { opsRoute: boolean; slowMainListOfA?: number }) {
  const seen: Seen[] = [];
  const json = (route: Route, body: unknown, status = 200) => route.fulfill({ status, contentType: 'application/json', body: JSON.stringify(body) });
  await page.addInitScript(([t]) => {
    localStorage.setItem('token', 'mock-token');
    if (!localStorage.getItem('tenantId')) localStorage.setItem('tenantId', t);
    localStorage.setItem('sessionActive', 'true');
    localStorage.setItem('user', JSON.stringify({ id: 'u1', email: 'maria@k3g.example', name: 'Maria' }));
  }, [A]);
  await page.route('**/api/v1/**', async (route) => {
    const url = new URL(route.request().url());
    const p = url.pathname.replace('/api/v1', '');
    const acting = route.request().headers()['x-omnira-acting-as'];
    seen.push({ path: p, acting, query: url.search });
    if (p.endsWith('/events') || p.includes('/presence')) return route.abort();
    if (p === '/me/operations') {
      return opts.opsRoute
        ? json(route, [
            { key: `m:${A}`, tenant_id: A, tenant_name: 'ISP Alfa', acting: 'member' },
            { key: `h:${HUB}:${B}`, tenant_id: B, tenant_name: 'ISP Beta', acting: `hub:${HUB}`, hub_id: HUB, hub_name: 'K3G Hub' },
          ])
        : route.fulfill({ status: 404, body: '404 page not found' });
    }
    if (p === '/tenants') return json(route, [{ id: A, legal_name: 'ISP Alfa' }]);
    if (p === '/hubs') return json(route, { items: [{ id: HUB, name: 'K3G Hub', role: 'hub_agent' }] });
    if (p === `/hubs/${HUB}/inbox`) {
      return json(route, { items: [], companies: [{ id: B, name: 'ISP Beta', full_context: true, unanswered: 1 }], has_more: false, count: 0, limit: 1 });
    }
    if (p.endsWith('/me/access')) return json(route, { permissions: ['conversation.read'], role_key: 'tenant_agent' });
    const t = p.match(/^\/tenants\/([^/]+)\/(.*)$/);
    if (t) {
      const [, tenant, sub] = t;
      // the mock server refuses a request whose acting value does not match the tenant (as the real middleware does)
      const ok = tenant === A ? acting === undefined || acting === 'member' : tenant === B ? acting === `hub:${HUB}` : false;
      if (!ok) return route.fulfill({ status: 404, body: 'not found' });
      const items = tenant === A
        ? [conv(A1, 'Cliente Alfa', { queue_name: 'Financeiro' })]
        : [conv(B1, 'Cliente Beta', { queue_name: 'Suporte', assigned_to_user_id: 'u9', assigned_to_name: 'Bia' }), conv(GB, 'x', { conversation_kind: 'group', wa_group_id: 'g', group_name: 'Grupo do Hub' })];
      if (sub === 'inbox/conversations') {
        if (url.searchParams.get('waiting') === 'true') return json(route, { items, has_more: false });
        if (tenant === A && opts.slowMainListOfA) await new Promise((r) => setTimeout(r, opts.slowMainListOfA));
        return json(route, { items: tenant === A ? [conv(AMAIN, 'Lista principal Alfa')] : items.slice(0, 1), has_more: false }).catch(() => undefined);
      }
      const one = sub.match(/^inbox\/conversations\/([^/]+)$/);
      if (one) return json(route, (tenant === A ? [conv(A1, 'Cliente Alfa'), conv(AMAIN, 'Lista principal Alfa')] : [conv(B1, 'Cliente Beta')]).find((c) => c.id === one[1]) ?? {}, one[1] === A1 || one[1] === AMAIN || one[1] === B1 ? 200 : 404);
      if (sub.endsWith('/messages')) return json(route, { items: [], has_more: false });
      return json(route, {}, 404);
    }
    return json(route, {}, 404);
  });
  return seen;
}

// Every request for an instance carried the acting value of that instance's operation: A as member (no header or "member"), B as the hub.
function expectNoWrongActing(seen: Seen[]) {
  for (const s of seen) {
    if (s.path.startsWith(`/tenants/${A}/`)) expect([undefined, 'member'], `${s.path} ${s.acting}`).toContain(s.acting);
    if (s.path.startsWith(`/tenants/${B}/`)) expect(s.acting, s.path).toBe(`hub:${HUB}`);
  }
}

test('the panel groups the operations, reads each with its own acting value and switches without a reload', async ({ page }) => {
  const seen = await install(page, { opsRoute: true });
  await page.goto('/inbox');
  const panel = page.getByRole('navigation', { name: 'Operações' });
  await expect(panel).toBeVisible();
  await expect(panel.getByRole('region', { name: 'ISP Alfa' })).toBeVisible();
  const beta = panel.getByRole('region', { name: 'ISP Beta via K3G Hub' });
  // ADR-0061 G4: the server returned the group (group.read delegated, inside the contract's queues): the client shows exactly what it got
  await expect(beta.getByLabel('2 esperando resposta')).toBeVisible();
  await page.evaluate(() => ((window as unknown as { __marker: number }).__marker = 42));
  // streams: the tab's operation by its InboxWorkspace, the other operation by the panel with its own acting value; nothing else
  await expect
    .poll(() => [...new Set(seen.filter((s) => s.path.endsWith('/inbox/events')).map((s) => `${s.path} ${s.acting ?? '-'}`))].sort())
    .toEqual([`/tenants/${A}/inbox/events -`, `/tenants/${B}/inbox/events hub:${HUB}`]);

  await beta.getByRole('button', { name: 'Expandir ISP Beta' }).click();
  await expect(beta.getByText('Grupo do Hub')).toBeVisible();
  await beta.getByText('Cliente Beta', { exact: true }).click();

  await expect(page).toHaveURL(new RegExp(`instancia=${B}&hub=${HUB}&conversation_id=${B1}`));
  expect(await page.evaluate(() => (window as unknown as { __marker?: number }).__marker)).toBe(42);
  expect(await page.evaluate(() => [sessionStorage.getItem('tenantId'), sessionStorage.getItem('actingHub')])).toEqual([B, HUB]);
  await expect.poll(() => seen.some((s) => s.path === `/tenants/${B}/inbox/conversations/${B1}`)).toBe(true);
  // the operation of the tab is now B: its section is the current one
  await expect(beta.getByRole('button', { name: /ISP Beta/ }).and(page.locator('[aria-current="true"]'))).toBeVisible();
  expectNoWrongActing(seen);
});

test('switching while the old operation list is still loading never shows it under the new operation', async ({ page }) => {
  const seen = await install(page, { opsRoute: true, slowMainListOfA: 2500 });
  await page.goto('/inbox');
  const beta = page.getByRole('navigation', { name: 'Operações' }).getByRole('region', { name: 'ISP Beta via K3G Hub' });
  await beta.getByRole('button', { name: 'Expandir ISP Beta' }).click();
  // A's main list (the InboxWorkspace of the tab's operation) was asked and has not answered yet
  await expect.poll(() => seen.some((s) => s.path === `/tenants/${A}/inbox/conversations` && !s.query.includes('waiting'))).toBe(true);
  await expect(page.getByText('Lista principal Alfa')).toHaveCount(0);
  await beta.getByText('Cliente Beta', { exact: true }).click();
  await expect(page).toHaveURL(new RegExp(`instancia=${B}&hub=${HUB}`));
  await page.waitForTimeout(3000); // A's late answer arrives in the meantime
  await expect(page.getByText('Lista principal Alfa')).toHaveCount(0);
  await expect(page.getByText('Cliente Beta').first()).toBeVisible();
  expectNoWrongActing(seen);
});

test('without the Workspace operations route the screen is the one of today (tabs, no panel)', async ({ page }) => {
  const seen = await install(page, { opsRoute: false });
  await page.goto(`/inbox?instancia=${A}&hub=${HUB}`); // ?hub= is ignored with the flag off
  await expect(page.getByRole('tablist', { name: 'Instâncias' })).toBeVisible();
  await expect(page.getByRole('navigation', { name: 'Operações' })).toHaveCount(0);
  await page.waitForTimeout(500);
  // only the boot probe asked for the operations; the screen did not
  expect(seen.filter((s) => s.path === '/me/operations').length).toBe(1);
  expect(await page.evaluate(() => sessionStorage.getItem('actingHub') ?? '')).toBe('');
  expectNoWrongActing(seen);
});

test('"Todas as operações": one list of every operation, labelled, filtered on the server, opening in its own operation', async ({ page }) => {
  const seen = await install(page, { opsRoute: true });
  await page.goto('/inbox');
  await page.getByRole('navigation', { name: 'Operações' }).getByRole('button', { name: 'Todas as operações' }).click();
  await expect(page).toHaveURL(/visao=todas/);
  const all = page.getByRole('region', { name: 'Todas as operações' });
  await expect(all.getByRole('button', { name: 'Cliente Alfa, ISP Alfa' })).toBeVisible();
  const beta = all.getByRole('button', { name: 'Cliente Beta, ISP Beta · via K3G Hub' });
  await expect(beta).toBeVisible();
  await expect(beta.getByText('Suporte')).toBeVisible();
  await expect(beta.getByText('Bia')).toBeVisible();
  await expect(all.getByRole('button', { name: 'Grupo do Hub, ISP Beta · via K3G Hub' })).toBeVisible();
  // the filters are the list's own parameters, sent to each operation with its own acting value
  await all.getByLabel('Tipo de conversa').selectOption('group');
  await expect.poll(() => seen.filter((s) => s.query.includes('conversation_kind=group')).map((s) => `${s.path} ${s.acting}`).sort()).toEqual([
    `/tenants/${A}/inbox/conversations member`,
    `/tenants/${B}/inbox/conversations hub:${HUB}`,
  ]);
  await all.getByLabel('Tipo de conversa').selectOption('');
  await page.evaluate(() => ((window as unknown as { __marker: number }).__marker = 7));
  await beta.click();
  await expect(page).toHaveURL(new RegExp(`instancia=${B}&hub=${HUB}&conversation_id=${B1}`));
  expect(await page.evaluate(() => (window as unknown as { __marker?: number }).__marker)).toBe(7);
  expect(await page.evaluate(() => [sessionStorage.getItem('tenantId'), sessionStorage.getItem('actingHub')])).toEqual([B, HUB]);
  expectNoWrongActing(seen);
});

test('"Todas" on a phone: a tab, a full-width list, and a row opens its conversation', async ({ page }) => {
  await page.setViewportSize({ width: 390, height: 844 });
  const seen = await install(page, { opsRoute: true });
  await page.goto('/inbox');
  await page.getByRole('tablist', { name: 'Instâncias' }).getByRole('tab', { name: /Todas/ }).click();
  const all = page.getByRole('region', { name: 'Todas as operações' });
  await expect(all).toBeVisible();
  await all.getByRole('button', { name: 'Cliente Alfa, ISP Alfa' }).click();
  await expect(page).toHaveURL(new RegExp(`instancia=${A}&conversation_id=${A1}`));
  expectNoWrongActing(seen);
});
