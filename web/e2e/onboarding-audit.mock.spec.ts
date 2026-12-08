import { test, expect, Page, Route } from '@playwright/test';

// "Pronto para atender?" on the administrator's Dashboard and Configurações > Auditoria, in a real browser with the API mocked (the server
// side is covered by the Go tests against PostgreSQL). ONBOARDING_SHOTS=<dir> saves screenshots.

const TENANT = '11111111-1111-1111-1111-111111111111';
const SHOTS = process.env.ONBOARDING_SHOTS;

async function install(page: Page, permissions: string[], auditCalls: URLSearchParams[] = []) {
  await page.addInitScript(([t]) => {
    localStorage.setItem('token', 'mock-token');
    localStorage.setItem('tenantId', t);
    localStorage.setItem('sessionActive', 'true');
    localStorage.setItem('user', JSON.stringify({ id: 'u-ana', email: 'ana.ribeiro@exemplo.com.br', name: 'Ana Ribeiro' }));
  }, [TENANT]);
  const json = (route: Route, body: unknown, status = 200) => route.fulfill({ status, contentType: 'application/json', body: JSON.stringify(body) });
  await page.route('**/api/v1/**', async (route) => {
    const url = new URL(route.request().url());
    const p = url.pathname.replace('/api/v1/tenants/' + TENANT, '');
    if (p.endsWith('/events') || p.endsWith('/presence/events')) return route.abort();
    if (p.endsWith('/me/access')) return json(route, { role_key: 'x', permissions, invitation_delivery_available: false });
    if (p === '/dashboard/snapshot') return json(route, { open_conversations: 0, open_tickets: 0, total_contacts: 0, unclassified_contacts: 0 });
    if (p === '/dashboard/readiness') {
      if (!permissions.includes('tenant.manage')) return json(route, 'forbidden', 403);
      return json(route, { channel_active: true, agent_with_queue: false, sector_with_hours: true, default_queue: true, crm_configured: false, crm_tested: false, first_conversation: false });
    }
    if (p === '/settings/inbox') return json(route, { wait_warn_minutes: 30, wait_danger_minutes: 120 });
    if (p === '/team') return json(route, { items: [{ membership_id: 'm1', user_id: 'u-ana', name: 'Ana Ribeiro', email: 'ana@x.com' }, { membership_id: 'm2', user_id: 'u-bruno', name: 'Bruno Costa', email: 'bruno@x.com' }] });
    if (p === '/audit') {
      if (!permissions.includes('audit.read')) return json(route, 'forbidden', 403);
      auditCalls.push(url.searchParams);
      return json(route, {
        items: [
          { id: 'e1', at: '2026-12-07T15:00:00Z', action: 'membership.role_changed', resource_type: 'membership', outcome: 'success', actor_id: 'u-ana', actor_name: 'Ana Ribeiro', facts: { role: 'tenant_supervisor' } },
          { id: 'e2', at: '2026-12-07T14:10:00Z', action: 'queue.default_changed', resource_type: 'queue', outcome: 'success', actor_id: 'u-bruno', actor_name: 'Bruno Costa' },
          { id: 'e3', at: '2026-12-07T13:00:00Z', action: 'channel.connection_created', resource_type: 'channel', outcome: 'success', actor_id: 'u-h', via: 'hub' },
        ],
      });
    }
    return json(route, { error: 'not mocked' }, 404);
  });
}

async function noHorizontalScroll(page: Page) {
  const overflow = await page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth);
  expect(overflow).toBeLessThanOrEqual(1);
}

test('administrador: checklist no Dashboard leva à tela que resolve e pode ser ocultado', async ({ page }) => {
  await install(page, ['dashboard.read', 'tenant.read', 'tenant.manage', 'audit.read']);
  await page.goto('/');
  const card = page.getByRole('region', { name: 'Pronto para atender?' });
  await expect(card).toBeVisible();
  await expect(card.getByText('3 de 5 etapas concluídas')).toBeVisible();
  await expect(card.getByTestId('readiness-crm').getByText('Opcional', { exact: true })).toBeVisible();
  if (SHOTS) await page.screenshot({ animations: 'disabled', path: `${SHOTS}/dashboard-checklist-desktop.png`, fullPage: true });

  await card.getByRole('link', { name: 'Abrir Pessoas' }).click();
  await expect(page).toHaveURL(/\/settings\/people$/);
  await page.goBack();
  await page.getByRole('button', { name: 'Ocultar nesta aba' }).click();
  await expect(page.getByRole('region', { name: 'Pronto para atender?' })).toHaveCount(0);
  await page.reload();
  await expect(page.getByText('Conversas abertas')).toBeVisible();
  await expect(page.getByRole('region', { name: 'Pronto para atender?' })).toHaveCount(0);
});

test('atendente: sem checklist e sem aba de auditoria', async ({ page }) => {
  await install(page, ['dashboard.read', 'tenant.read']);
  await page.goto('/');
  await expect(page.getByText('Conversas abertas')).toBeVisible();
  await expect(page.getByText('Pronto para atender?')).toHaveCount(0);
  await page.goto('/settings/general');
  await expect(page.getByLabel(/Atenção/)).toBeVisible();
  await expect(page.getByRole('link', { name: 'Auditoria' })).toHaveCount(0);
});

test('auditoria: aba em Configurações, lista e filtros', async ({ page }) => {
  const calls: URLSearchParams[] = [];
  await install(page, ['dashboard.read', 'tenant.read', 'tenant.manage', 'audit.read', 'membership.read'], calls);
  await page.goto('/settings/general');
  await page.getByRole('navigation', { name: 'Seções de configurações' }).getByRole('link', { name: 'Auditoria' }).click();
  await expect(page).toHaveURL(/\/settings\/audit$/);
  const list = page.getByRole('list', { name: /Mudanças registradas/ });
  await expect(list.getByText('Função alterada')).toBeVisible();
  await expect(list.getByText('pelo Hub')).toBeVisible();
  if (SHOTS) await page.screenshot({ animations: 'disabled', path: `${SHOTS}/auditoria-desktop.png`, fullPage: true });

  await page.locator('#audit-action').selectOption({ label: 'Filas' });
  await expect.poll(() => calls.at(-1)?.get('action')).toBe('queue.');
  await page.locator('#audit-actor').selectOption({ label: 'Bruno Costa' });
  await expect.poll(() => calls.at(-1)?.get('actor')).toBe('u-bruno');

  await page.setViewportSize({ width: 390, height: 844 });
  await page.getByRole('button', { name: 'Limpar filtros' }).click();
  await expect(list.getByText('Função alterada')).toBeVisible();
  await noHorizontalScroll(page);
  if (SHOTS) await page.screenshot({ animations: 'disabled', path: `${SHOTS}/auditoria-390.png`, fullPage: true });
  await page.goto('/');
  await expect(page.getByRole('region', { name: 'Pronto para atender?' })).toBeVisible();
  await noHorizontalScroll(page);
  if (SHOTS) await page.screenshot({ animations: 'disabled', path: `${SHOTS}/dashboard-checklist-390.png`, fullPage: true });
});
