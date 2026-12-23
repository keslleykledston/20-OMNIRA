import { test, expect, Page } from '@playwright/test';

// Aparência (claro/escuro × OMNIRA/K3G) em um navegador real, com a API mockada: aplicada antes do bundle, legível e sem estourar a largura.
// As capturas ficam em test-results/appearance/ para conferência visual.

const TENANT = '11111111-1111-1111-1111-111111111111';
const now = '2026-10-06T12:00:00Z';
const id = (n: number) => `d0d0d0d0-0000-0000-0000-0000000000a${n}`;
const conversation = (n: number, name: string, preview: string, extra = {}) => ({ id: id(n), contact_name: name, contact_phone: `+551198888777${n}`, status: 'open', created_at: now, updated_at: now, last_message_at: now, last_message_direction: 'inbound', last_message_preview: preview, unread_count: n % 3, ...extra });
const CONVERSATIONS = [conversation(1, 'Maria Souza', 'Continua sem conexão desde cedo'), conversation(2, 'João Lima', 'Obrigado, resolvido!'), conversation(3, 'Provedor Norte', 'Segue o comprovante')];
const HUB = '99999999-0000-0000-0000-000000000001';
const person = (n: number, name: string, kind: string, status = 'active') => ({ subject_type: 'contact', id: id(n), display_name: name, phone_e164: `+551198888777${n}`, email: '', status, kind, account_count: 0, created_at: now, updated_at: now, last_interaction_at: now, channels: ['whatsapp'], open_conversation_count: n % 2 });
const ACCESS = {
  hub_id: HUB, hub_name: 'K3G Solutions', invitations: [],
  instances: [{ tenant_id: 'A', name: 'ISP Roraima', tenant_status: 'active', contract_status: 'active', admins: [{ user_id: 'a', email: 'adm@roraima.example', name: 'Ana' }], direct_agents: 2, hub_agents: 1 }],
  agents: [{ user_id: 'x', email: 'x@k3g.example', name: 'Xavier', hub_role: 'hub_agent', grants: [{ tenant_id: 'A', mode: 'read' }], direct_instances: [], instances: 1 }],
};
const message = (n: number, direction: string, body: string) => ({ id: `m${n}`, conversation_id: id(1), direction, message_type: 'text', body, status: direction === 'inbound' ? 'received' : 'read', created_at: `2026-10-06T12:0${n}:00Z` });

async function setup(page: Page, mode: string, brand: string, hub = false) {
  await page.addInitScript(([t, m, b]) => {
    localStorage.setItem('token', 'mock-token');
    localStorage.setItem('tenantId', t);
    localStorage.setItem('sessionActive', 'true');
    localStorage.setItem('user', JSON.stringify({ id: 'u1', email: 'agent@example.test', name: 'Ana Atendente' }));
    if (localStorage.getItem('omnira.appearance.mode') === null) {
      localStorage.setItem('omnira.appearance.mode', m);
      localStorage.setItem('omnira.appearance.brand', b);
    }
  }, [TENANT, mode, brand]);
  await page.route('**/api/v1/**', async (route) => {
    const url = new URL(route.request().url());
    const p = url.pathname.replace('/api/v1/tenants/' + TENANT, '');
    const json = (body: unknown, status = 200) => route.fulfill({ status, contentType: 'application/json', body: JSON.stringify(body) });
    if (url.pathname === '/api/v1/tenants') return json([{ id: TENANT, legal_name: 'ISP Teste' }]);
    if (url.pathname === '/api/v1/auth/mode') return json({ mode: 'oidc', dev_auth: false });
    if (hub && url.pathname === '/api/v1/hubs') return json({ items: [{ id: HUB, name: 'K3G Solutions', role: 'hub_admin', can_manage_companies: false, can_manage_access: true }] });
    if (url.pathname === `/api/v1/hubs/${HUB}/access`) return json(ACCESS);
    if (url.pathname === `/api/v1/hubs/${HUB}/pools`) return json({ items: [] });
    if (p.endsWith('/people')) return json({ items: [person(1, 'Maria Souza', 'customer'), person(2, 'João Lima', 'unclassified'), person(3, 'Provedor Norte', 'customer', 'blocked')], has_more: false, count: 3, limit: 20, total: 3 });
    if (p.endsWith('/events') || p.includes('/presence')) return route.abort();
    if (p.endsWith('/me/access')) return json({ permissions: ['conversation.claim', 'ticket.read', 'tenant.manage'], role_key: 'tenant_admin' });
    if (p === '/inbox/conversations') return json({ items: CONVERSATIONS, has_more: false });
    if (p === `/inbox/conversations/${id(1)}`) return json(CONVERSATIONS[0]);
    if (p.endsWith('/messages')) return json({ items: [message(1, 'inbound', 'Bom dia! Estou sem internet.'), message(2, 'outbound', 'Bom dia, Maria. Vou verificar o seu link agora.'), message(3, 'inbound', 'Continua sem conexão desde cedo')], has_more: false });
    if (p.endsWith('/ticket')) return json({ local_ticket_id: 'lt-1', linked: false });
    if (p.endsWith('/crm/companies') || p.endsWith('/topics') || p.endsWith('/ambiguities')) return json({ items: [] });
    return json({ error: 'not mocked' }, 404);
  });
}

const shot = (page: Page, name: string) => page.screenshot({ path: `test-results/appearance/${name}.png` });
const noSideScroll = async (page: Page) => expect(await page.evaluate(() => document.documentElement.scrollWidth - window.innerWidth)).toBeLessThanOrEqual(0);

for (const brand of ['omnira', 'k3g'])
  for (const mode of ['light', 'dark']) {
    const tag = `${brand}-${mode}`;
    test(`${tag}: computador`, async ({ page }) => {
      await setup(page, mode, brand);
      await page.goto('/inbox');
      await expect(page.locator('html')).toHaveAttribute('data-theme', mode);
      await expect(page.locator('html')).toHaveAttribute('data-brand', brand);
      await page.getByText('Maria Souza').first().click();
      await expect(page.getByText('Vou verificar o seu link agora')).toBeVisible();
      await shot(page, `${tag}-conversas`);

      await page.goto('/settings/general');
      await page.getByRole('button', { name: 'Aparência' }).click();
      await expect(page.getByRole('dialog', { name: 'Aparência' })).toBeVisible();
      if (brand === 'k3g') {
        // Manual da marca: um logotipo por tela, com pelo menos 50px de largura, carregado de verdade.
        const logo = page.getByRole('img', { name: 'K3G Solutions' });
        await expect(logo).toHaveCount(1);
        expect((await logo.boundingBox())!.width).toBeGreaterThanOrEqual(50);
        expect(await logo.evaluate((i: HTMLImageElement) => i.naturalWidth)).toBeGreaterThan(0);
      }
      await noSideScroll(page);
      await shot(page, `${tag}-configuracoes`);
      for (const [path, name] of [['/contacts', 'contatos'], ['/channels', 'canais']]) {
        await page.goto(path);
        await expect(page.getByRole('heading').first()).toBeVisible();
        await shot(page, `${tag}-${name}`);
      }
      await setup(page, mode, brand, true);
      await page.goto('/admin/acessos');
      await expect(page.getByText('Xavier').first()).toBeVisible();
      await expect(page.locator('html')).toHaveAttribute('data-theme', mode);
      await shot(page, `${tag}-console`);

      await page.goto('/login?reason=signed_out');
      await expect(page.getByRole('button', { name: 'Continuar com SSO' })).toBeVisible();
      await shot(page, `${tag}-login`);
    });

    test(`${tag}: celular`, async ({ page }) => {
      await page.setViewportSize({ width: 360, height: 740 });
      await setup(page, mode, brand);
      await page.goto('/inbox');
      // No celular a tela de conversas já abre a primeira conversa.
      await expect(page.getByText('Vou verificar o seu link agora')).toBeVisible();
      await noSideScroll(page);
      await shot(page, `${tag}-celular`);
      await page.getByRole('button', { name: 'Mais', exact: true }).click();
      const k3g = page.getByRole('radio', { name: 'K3G Solutions' });
      await k3g.scrollIntoViewIfNeeded();
      await shot(page, `${tag}-celular-mais`);
      await noSideScroll(page);
    });
  }

test('a escolha vale já no próximo carregamento, antes de o bundle rodar', async ({ page }) => {
  await setup(page, 'light', 'omnira');
  await page.goto('/settings/general');
  await page.getByRole('button', { name: 'Aparência' }).click();
  await page.getByText('Escuro', { exact: true }).click();
  await page.getByText('K3G Solutions', { exact: true }).click();
  await page.route('**/assets/*.js', (r) => r.abort());
  await page.reload({ waitUntil: 'commit' });
  await expect(page.locator('html')).toHaveAttribute('data-theme', 'dark');
  await expect(page.locator('html')).toHaveAttribute('data-brand', 'k3g');
});
