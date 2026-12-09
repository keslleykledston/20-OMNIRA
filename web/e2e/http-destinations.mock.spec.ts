import { test, expect, Page, Route } from '@playwright/test';

// Destinos HTTP dos fluxos (ADR-0019 adendo) em um navegador real, API MOCKADA: o administrador chega pela subseção de Integrações,
// cadastra um destino com credencial (campo de senha, só escrito) e o corpo enviado não tem campo de faixa privada.

const TENANT = '11111111-1111-1111-1111-111111111111';

async function install(page: Page, posted: unknown[]) {
  const json = (route: Route, body: unknown, status = 200) => route.fulfill({ status, contentType: 'application/json', body: JSON.stringify(body) });
  const items: Record<string, unknown>[] = [];
  await page.addInitScript(([t]) => {
    localStorage.setItem('token', 'mock-token');
    localStorage.setItem('tenantId', t);
    localStorage.setItem('sessionActive', 'true');
    localStorage.setItem('user', JSON.stringify({ id: 'u1', email: 'admin@example.com', name: 'Admin' }));
  }, [TENANT]);
  await page.route('**/api/v1/**', async (route) => {
    const p = new URL(route.request().url()).pathname.replace('/api/v1', '');
    if (p.endsWith('/events') || p.includes('/presence')) return route.abort();
    if (p.endsWith('/me/access')) return json(route, { role_key: 'tenant_admin', permissions: ['integration.read', 'integration.manage', 'flow.view', 'tenant.read'] });
    if (p.endsWith('/integrations/apps')) return json(route, { items: [], count: 0 });
    if (p.endsWith('/flow-http-destinations')) {
      if (route.request().method() === 'POST') {
        const body = route.request().postDataJSON();
        posted.push(body);
        const d = { id: 'd1', name: body.name, base_url: body.base_url, auth_kind: body.auth_kind, auth_header: body.auth_header, has_secret: !!body.secret, active: body.active };
        items.push(d);
        return json(route, d, 201);
      }
      return json(route, { items });
    }
    return route.fulfill({ status: 404, body: '' });
  });
}

test('o administrador cadastra um destino HTTP pela área de Integrações', async ({ page }) => {
  const posted: Record<string, unknown>[] = [];
  await install(page, posted);
  await page.goto('/settings/integrations/apps');
  await page.getByRole('link', { name: 'Destinos HTTP dos fluxos' }).first().click();
  await expect(page).toHaveURL(/\/settings\/integrations\/http-destinations$/);
  await page.getByRole('button', { name: /Novo destino/ }).first().click();
  const panel = page.getByRole('dialog', { name: 'Novo destino HTTP' });
  await expect(panel).toBeVisible({ timeout: 15_000 });
  await expect(panel.getByText(/destino permitido para os fluxos/i)).toBeVisible();
  await panel.getByLabel('Nome').fill('ERP');
  await panel.getByLabel('Endereço base').fill('https://erp.example.com/api');
  await panel.getByLabel('Credencial').selectOption('bearer');
  const secret = panel.getByLabel('Segredo');
  await expect(secret).toHaveAttribute('type', 'password');
  await secret.fill('tok-123');
  await panel.getByRole('button', { name: 'Salvar destino' }).click();
  await expect(page.getByLabel('Destino ERP')).toBeVisible();
  await expect(page.getByText('tok-123')).toHaveCount(0);
  expect(posted).toEqual([{ name: 'ERP', base_url: 'https://erp.example.com/api', auth_kind: 'bearer', auth_header: null, secret: 'tok-123', active: true }]);
  await page.screenshot({ path: '/data/cafegpt/tmp/pw-results/http-destinations.png' });
});
