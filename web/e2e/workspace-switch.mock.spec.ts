import { test, expect, Page, Route } from '@playwright/test';

// Workspace operations (W2): switching instance without a page reload, and the operation kept per tab. Real browser, real frontend, API mocked.
// The authorization itself is proven by Go tests against real PostgreSQL (internal/hub/adapters operations + serving); here: the screen.

const A = 'aaaaaaaa-0000-0000-0000-00000000000a';
const B = 'bbbbbbbb-0000-0000-0000-00000000000b';

type Seen = { path: string; acting?: string };

async function install(page: Page, opts: { opsRoute: boolean; seen: Seen[] }) {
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
    opts.seen.push({ path: p, acting: route.request().headers()['x-omnira-acting-as'] });
    if (p.endsWith('/events') || p.includes('/presence')) return route.abort();
    if (p === '/me/operations') {
      return opts.opsRoute
        ? json(route, [
            { key: `m:${A}`, tenant_id: A, tenant_name: 'ISP Alfa', acting: 'member' },
            { key: `m:${B}`, tenant_id: B, tenant_name: 'ISP Beta', acting: 'member' },
          ])
        : route.fulfill({ status: 404, body: '404 page not found' });
    }
    if (p === '/tenants') return json(route, [{ id: A, legal_name: 'ISP Alfa' }, { id: B, legal_name: 'ISP Beta' }]);
    if (p === '/hubs') return json(route, { items: [] });
    return route.fulfill({ status: 404, body: 'not found' });
  });
}

async function switchTo(page: Page, id: string) {
  await page.getByLabel('Trocar de instância').selectOption(id);
}

test('with the operations route, switching instance keeps the page (no reload) and the next requests name the new tenant', async ({ page }) => {
  const seen: Seen[] = [];
  await install(page, { opsRoute: true, seen });
  await page.goto('/settings/password');
  await expect(page.getByLabel('Trocar de instância')).toBeVisible();
  // a marker that only survives if the document is NOT reloaded
  await page.evaluate(() => ((window as unknown as { __marker: number }).__marker = 42));
  const before = seen.length;
  await switchTo(page, B);
  await expect(page).toHaveURL(/\/$/);
  expect(await page.evaluate(() => (window as unknown as { __marker?: number }).__marker)).toBe(42);
  expect(await page.evaluate(() => sessionStorage.getItem('tenantId'))).toBe(B);
  await expect.poll(() => seen.slice(before).some((s) => s.path.startsWith(`/tenants/${B}/`))).toBe(true);
  expect(seen.slice(before).some((s) => s.path.startsWith(`/tenants/${A}/`))).toBe(false);
});

test('without the operations route, switching is a full navigation, as before', async ({ page }) => {
  const seen: Seen[] = [];
  await install(page, { opsRoute: false, seen });
  await page.goto('/settings/password');
  await expect(page.getByLabel('Trocar de instância')).toBeVisible();
  await page.evaluate(() => ((window as unknown as { __marker: number }).__marker = 42));
  await switchTo(page, B);
  await expect(page).toHaveURL(/\/$/);
  await expect.poll(() => page.evaluate(() => (window as unknown as { __marker?: number }).__marker ?? null)).toBe(null);
  expect(await page.evaluate(() => localStorage.getItem('tenantId'))).toBe(B);
});

test('two tabs: switching in one does not change the other', async ({ context }) => {
  const seenA: Seen[] = [];
  const seenB: Seen[] = [];
  const tab1 = await context.newPage();
  await install(tab1, { opsRoute: true, seen: seenA });
  await tab1.goto('/settings/password');
  const tab2 = await context.newPage();
  await install(tab2, { opsRoute: true, seen: seenB });
  await tab2.goto('/settings/password');
  await expect(tab2.getByLabel('Trocar de instância')).toBeVisible();

  await switchTo(tab1, B);
  await expect(tab1).toHaveURL(/\/$/);
  // tab 2 still works in A: its own requests keep naming A
  const before = seenB.length;
  await tab2.goto('/');
  await expect.poll(() => seenB.slice(before).some((s) => s.path.startsWith(`/tenants/${A}/`))).toBe(true);
  expect(seenB.slice(before).some((s) => s.path.startsWith(`/tenants/${B}/`))).toBe(false);
  expect(await tab2.evaluate(() => sessionStorage.getItem('tenantId'))).toBe(A);
});
