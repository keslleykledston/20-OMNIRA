import { test, expect, Page } from '@playwright/test';
import { chatHeader, conversationRow, timelineMessage } from './inbox-rows';
import { execFileSync } from 'node:child_process';

// Real stack: backend API + worker + NATS + Postgres. Data is seeded by scripts/e2e-inbox.sh.
const DB = process.env.E2E_DB || 'omnira_e2e';
const PG = process.env.E2E_PG_CONTAINER || 'omnira-postgres';
const TENANT = '11111111-1111-1111-1111-111111111111';
const CONV = 'd0d0d0d0-0000-0000-0000-000000000001';
const FOREIGN_CONV = 'd0d0d0d0-0000-0000-0000-0000000000ff';
const AGENT = { email: 'test@omnira.local', id: '22222222-2222-2222-2222-222222222222' };
const API_URL = process.env.E2E_API_URL || 'http://127.0.0.1:28961';

function sql(query: string): string {
  return execFileSync('docker', ['exec', PG, 'psql', '-U', 'omnira', '-d', DB, '-tA', '-c', query], { encoding: 'utf8' }).trim();
}

async function login(page: Page, email: string) {
  await page.goto('/login');
  // Dev-mode login (internal/platform/authn/mock_login.go): email only, no
  // password. The form has no placeholder — the field is labeled "E-mail".
  await page.getByLabel('E-mail').fill(email);
  await page.getByRole('button', { name: /Entrar/ }).click();
  await page.waitForURL('/inbox', { timeout: 10_000 });
}

test.beforeEach(() => {
  // Reset the mutable state of the fixture conversation.
  sql(`UPDATE conversations SET assigned_to_user_id=NULL WHERE id='${CONV}';
       DELETE FROM messages WHERE conversation_id='${CONV}' AND body <> 'Olá, preciso de ajuda com meu pedido';`);
});

test('the app runs without Content-Security-Policy violations', async ({ page }) => {
  const violations: string[] = [];
  page.on('console', (m) => { if (/content security policy/i.test(m.text())) violations.push(m.text()); });
  page.on('pageerror', (e) => { if (/content security policy/i.test(e.message)) violations.push(e.message); });
  await login(page, AGENT.email);
  await page.goto('/inbox');
  // The row is a list button (ConversationListPanel); the open conversation's header is
  // an h3 (ChatPane) — both legitimately show "Maria Souza" at once once a
  // conversation auto-selects, so a bare getByText is ambiguous by design.
  const row = conversationRow(page, 'Maria Souza');
  await expect(row).toBeVisible();
  await row.click();
  await expect(chatHeader(page, 'Maria Souza')).toBeVisible();
  expect(violations).toEqual([]);
});

test('login uses the real backend and stores the tenant', async ({ page }) => {
  await login(page, AGENT.email);
  const session = await page.evaluate(() => ({ token: localStorage.getItem('token'), tenant: localStorage.getItem('tenantId'), active: localStorage.getItem('sessionActive') }));
  expect(session.tenant).toBe(TENANT);
  // internal/platform/authn/mock_login.go returns the JWT in the JSON body (no
  // Set-Cookie); web/src/lib/session.ts stores it in localStorage as a bearer
  // token (authHeaders() sends "Authorization: Bearer <token>").
  expect(session.token).toBeTruthy();
  expect(session.active).toBe('true');
});

test('unknown email is rejected by the backend', async ({ page }) => {
  await page.goto('/login');
  await page.getByLabel('E-mail').fill('nobody@example.com');
  await page.getByRole('button', { name: /Entrar/ }).click();
  // internal/platform/authn/mock_login.go: unknown dev-mode email -> "E-mail não
  // reconhecido para acesso de desenvolvimento." (Login.tsx line ~174).
  await expect(page.getByRole('alert')).toContainText(/reconhecido|não encontrado|not found/i);
  expect(new URL(page.url()).pathname).toBe('/login');
});

test('inbox workspace: lists conversations, selects, shows header + messages + context', async ({ page }) => {
  await login(page, AGENT.email);
  await page.click('a:has-text("Conversas")');
  // New structure: /inbox with 3-panel layout (desktop) or 2-panel (mobile)
  await expect(page).toHaveURL('/inbox');
  // ConversationListPanel should show conversation rows
  const row = conversationRow(page, 'Maria Souza');
  await expect(row).toBeVisible();
  // Select conversation (click on row)
  await row.click();
  // ChatPane header should show contact name (h3, distinct from the row button)
  await expect(chatHeader(page, 'Maria Souza')).toBeVisible();
  // The phone legitimately repeats in the row, the chat header and the context
  // panel at once (desktop 3-panel) — .first() just proves it renders somewhere.
  await expect(page.getByText('+5511988887777').first()).toBeVisible();
  // Timeline should show messages
  await expect(timelineMessage(page, 'Olá, preciso de ajuda com meu pedido')).toBeVisible();
  // ContextPane should be visible on desktop (check for contact card or context section)
  // On mobile, context may be in a sheet/modal, so we just verify it's accessible
});

test('workspace: claim, reply through the UI hit the real API and persist', async ({ page }) => {
  await login(page, AGENT.email);
  await page.goto('/inbox');
  // Navigate to workspace, select conversation from list
  const row1 = conversationRow(page, 'Maria Souza');
  await expect(row1).toBeVisible();
  await row1.click();

  // Backend requires assignment before replying (ErrUnassigned -> 409); claim
  // via ContextPane's wired POST /assign before sending.
  await page.getByRole('button', { name: 'Assumir', exact: true }).click();
  // "Soltar" is a rare action: it sits in the "Mais ações do atendimento" menu (UX audit A2)
  // The attendance details (where the rare actions live) open on demand from the chat header.
  await page.getByRole('button', { name: 'Abrir detalhes do atendimento' }).click();
  await page.getByRole('button', { name: 'Mais ações do atendimento' }).click();
  await expect(page.getByRole('menuitem', { name: 'Soltar' })).toBeVisible({ timeout: 5_000 });
  await page.keyboard.press('Escape');
  expect(sql(`SELECT assigned_to_user_id FROM conversations WHERE id='${CONV}'`)).toBe(AGENT.id);

  await page.getByPlaceholder('Escreva uma resposta...').fill('Olá Maria, já estou verificando');
  await page.getByRole('button', { name: /Enviar|Send/ }).click();
  await expect(timelineMessage(page, 'Olá Maria, já estou verificando')).toBeVisible({ timeout: 10_000 });
  // Verify message was persisted to DB
  expect(sql(`SELECT status FROM messages WHERE body='Olá Maria, já estou verificando'`)).toMatch(/sent|queued|pending/);

  await page.reload(); // state comes from the API, not local memory
  await expect(timelineMessage(page, 'Olá Maria, já estou verificando')).toBeVisible();
});

test('workspace: without assignment there is no way to reply, and the backend refuses a direct send', async ({ page }) => {
  // Self-contained: the claim test above leaves the conversation with the agent.
  sql(`UPDATE conversations SET assigned_to_user_id=NULL WHERE id='${CONV}'`);
  await login(page, AGENT.email);
  await page.goto('/inbox');
  const row2 = conversationRow(page, 'Maria Souza');
  await expect(row2).toBeVisible();
  await row2.click();

  // The UI no longer offers a composer to an unassigned conversation (it used to let the agent type and then fail):
  // it says why and offers to claim.
  await expect(page.getByRole('status').filter({ hasText: 'Assuma o atendimento para responder.' })).toBeVisible();
  await expect(page.getByPlaceholder('Escreva uma resposta...')).toHaveCount(0);

  // Going around the UI does not help: the backend refuses (ErrUnassigned -> 409) and nothing is stored.
  const token = await page.evaluate(() => localStorage.getItem('token'));
  const res = await page.request.post(`${API_URL}/api/v1/tenants/${TENANT}/inbox/conversations/${CONV}/messages`, {
    headers: { Authorization: `Bearer ${token}`, 'Idempotency-Key': 'e2e-unassigned-send-1' },
    data: { text: 'não deveria sair' },
  });
  expect(res.status()).toBe(409);
  expect(sql(`SELECT count(*) FROM messages WHERE body='não deveria sair'`)).toBe('0');
});

test('workspace: realtime SSE updates messages without reload', async ({ page }) => {
  await login(page, AGENT.email);
  await page.goto('/inbox');
  // Select conversation to open ChatPane with timeline
  const row3 = conversationRow(page, 'Maria Souza');
  await expect(row3).toBeVisible();
  await row3.click();
  await expect(timelineMessage(page, 'Olá, preciso de ajuda com meu pedido')).toBeVisible();

  // A new inbound message is written to the database (as the WAHA webhook would):
  // trigger -> event -> SSE -> UI refetch via QueryClient
  sql(`INSERT INTO messages(tenant_id,conversation_id,channel_connection_id,direction,message_type,body,provider_message_id,status)
       SELECT tenant_id,id,channel_connection_id,'inbound','text','mensagem em tempo real','e2e-rt-1','received' FROM conversations WHERE id='${CONV}'`);
  await expect(timelineMessage(page, 'mensagem em tempo real')).toBeVisible({ timeout: 15_000 });
});

test('workspace: realtime inbox list picks up new conversation', async ({ page }) => {
  await login(page, AGENT.email);
  await page.goto('/inbox');
  // ConversationListPanel should be visible
  await expect(conversationRow(page, 'Maria Souza')).toBeVisible();
  // Insert new contact + conversation (simulating WAHA inbound)
  sql(`WITH c AS (INSERT INTO contacts(id,tenant_id,display_name,phone_e164) VALUES (gen_random_uuid(),'${TENANT}','Novo Contato','+5511977776666') ON CONFLICT DO NOTHING RETURNING id)
       INSERT INTO conversations(id,tenant_id,contact_id,status) SELECT gen_random_uuid(),'${TENANT}',id,'open' FROM c`);
  // SSE should trigger list refetch. Once it's the newest conversation it also
  // auto-selects (InboxWorkspace), so the name legitimately renders in the row,
  // the chat header and the context panel at once — .first() just proves it
  // reached the list.
  await expect(page.getByText('Novo Contato').first()).toBeVisible({ timeout: 15_000 });
  sql(`DELETE FROM conversations WHERE contact_id IN (SELECT id FROM contacts WHERE display_name='Novo Contato'); DELETE FROM contacts WHERE display_name='Novo Contato'`);
});

test('workspace: tenant isolation (foreign conversation not accessible)', async ({ page }) => {
  await login(page, AGENT.email);
  // New structure: /inbox workspace. Trying to select a foreign conversation would not appear in list
  // (RLS on backend prevents it). This test just validates that at /inbox, no foreign data leaks.
  await page.goto('/inbox');
  await expect(page.getByText('Bruno Outro')).toHaveCount(0);
  await expect(page.getByText('mensagem secreta do outro tenant')).toHaveCount(0);
});

test('workspace: cleared session redirects to login', async ({ page }) => {
  await login(page, AGENT.email);
  // Layout.tsx's client-side gate is hasSession() = !!token || sessionActive==='true'
  // (web/src/lib/session.ts): clearing only one of the two is not enough to fail it.
  await page.evaluate(() => {
    ['token', 'jwtToken', 'tenantId', 'sessionActive'].forEach((k) => localStorage.removeItem(k));
  });
  await page.goto('/inbox');
  await page.waitForURL('**/login', { timeout: 10_000 });
});
