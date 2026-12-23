import { test, expect, Page } from '@playwright/test';

// O painel "Detalhes do atendimento" em um navegador real, com a API mockada: largura legível mesmo quando o navegador guardou
// o tamanho "recolhido" (que só o Copiloto sabe desenhar) e gaveta quando a linha não comporta as três colunas.

const TENANT = '11111111-1111-1111-1111-111111111111';
const CONV = 'd0d0d0d0-0000-0000-0000-0000000000a1';

async function open(page: Page, paneWidth = 560) {
  const now = '2026-10-06T12:00:00Z';
  await page.addInitScript(([t, w]) => {
    localStorage.setItem('token', 'mock-token');
    localStorage.setItem('tenantId', t);
    localStorage.setItem('sessionActive', 'true');
    localStorage.setItem('user', JSON.stringify({ id: 'u1', email: 'agent@example.test', name: 'Atendente' }));
    localStorage.setItem('omnira.copilot.size', 'collapsed');
    localStorage.setItem('omnira.copilot.width', w);
  }, [TENANT, String(paneWidth)]);
  const conversation = { id: CONV, contact_name: 'Maria Souza', contact_phone: '+5511988887777', status: 'open', created_at: now, updated_at: now, last_message_at: now, last_message_direction: 'inbound', last_message_preview: 'preciso de ajuda' };
  await page.route('**/api/v1/**', async (route) => {
    const url = new URL(route.request().url());
    const p = url.pathname.replace('/api/v1/tenants/' + TENANT, '');
    const json = (body: unknown, status = 200) => route.fulfill({ status, contentType: 'application/json', body: JSON.stringify(body) });
    if (url.pathname === '/api/v1/tenants') return json([{ id: TENANT, legal_name: 'ISP Teste' }]);
    if (p.endsWith('/events') || p.includes('/presence')) return route.abort();
    if (p.endsWith('/me/access')) return json({ permissions: ['conversation.claim', 'ticket.read'], role_key: 'tenant_agent' });
    if (p === '/inbox/conversations') return json({ items: [conversation], has_more: false });
    if (p === `/inbox/conversations/${CONV}`) return json(conversation);
    if (p.endsWith('/messages')) return json({ items: [{ id: 'm1', conversation_id: CONV, direction: 'inbound', message_type: 'text', body: 'preciso de ajuda', status: 'received', created_at: now }], has_more: false });
    if (p.endsWith('/ticket')) return json({ local_ticket_id: 'lt-1', linked: false });
    if (p.endsWith('/crm/companies') || p.endsWith('/topics') || p.endsWith('/ambiguities')) return json({ items: [] });
    return json({ error: 'not mocked' }, 404);
  });
  await page.goto('/inbox');
  await page.getByText('Maria Souza').first().click();
}

/** Nada cortado: as ações cabem no painel e os filtros da lista não ficam um por cima do outro. */
async function expectNothingClipped(page: Page) {
  const pane = (await tabs(page).boundingBox())!;
  for (const name of ['Assumir', 'Finalizar atendimento', 'Mais ações do atendimento']) {
    const b = (await page.getByRole('region', { name: 'Atendimento', exact: true }).getByRole('button', { name, exact: true }).boundingBox())!;
    expect(b.x + b.width, name).toBeLessThanOrEqual(pane.x + pane.width);
  }
  const overflow = await page.getByRole('tablist', { name: 'Filtros principais' }).getByRole('tab', { includeHidden: true }).evaluateAll((els) => els.filter((e) => e.scrollWidth > e.clientWidth).map((e) => e.textContent));
  expect(overflow).toEqual([]);
}

const tabs = (page: Page) => page.getByRole('tablist', { name: 'Contexto do atendimento' });

for (const [width, pane] of [[1280, 320], [1280, 560], [1515, 360], [1920, 560]]) {
  test(`${width}px, painel de ${pane}px: fica inteiro na tela e legível`, async ({ page }) => {
    await page.setViewportSize({ width, height: 900 });
    await open(page, pane);
    await expect(tabs(page)).toBeVisible();
    const box = (await tabs(page).boundingBox())!;
    expect(box.width).toBeGreaterThanOrEqual(300);
    expect(box.x + box.width).toBeLessThanOrEqual(width);
    await expectNothingClipped(page);
    await page.screenshot({ path: `test-results/inbox-details/${width}-${pane}.png` });
  });
}

test('1060px: a conversa fica com o espaço e os detalhes abrem em gaveta', async ({ page }) => {
  await page.setViewportSize({ width: 1060, height: 800 });
  await open(page);
  await expect(page.getByText('preciso de ajuda').last()).toBeVisible();
  await expect(tabs(page)).toHaveCount(0);
  await page.getByRole('button', { name: /detalhes|contexto|informações/i }).first().click();
  const drawer = page.getByRole('dialog', { name: 'Detalhes do atendimento' });
  await expect(drawer).toBeVisible();
  expect((await tabs(page).boundingBox())!.width).toBeGreaterThanOrEqual(300);
  await expectNothingClipped(page);
  await page.screenshot({ path: 'test-results/inbox-details/1060.png' });
});
