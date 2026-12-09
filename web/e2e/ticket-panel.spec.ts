import { test, expect, Page } from '@playwright/test';
import { conversationRow } from './inbox-rows';
import { execFileSync } from 'node:child_process';

const DB = process.env.E2E_DB || 'omnira_e2e';
const PG = process.env.E2E_PG_CONTAINER || 'omnira-postgres';
const TENANT = '11111111-1111-1111-1111-111111111111';
const CONV_WITH_CRM = 'd0d0d0d0-0000-0000-0000-000000000002';
const CRM_CONTACT = { id: 'c0c0c0c0-0000-0000-0000-0000000000c2', name: 'Carla CRM', phone: '+5511955554444' };
const CRM_CONTACT_ID = 'aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee';
const AGENT = { email: 'test@omnira.local', id: '22222222-2222-2222-2222-222222222222' };
// a conversation the agent already holds, used only by the containment test
const HELD = { conv: 'd0d0d0d0-0000-0000-0000-000000000003', contact: 'c0c0c0c0-0000-0000-0000-0000000000c3', name: 'Contato Retido' };
const API_URL = process.env.E2E_API_URL || 'http://127.0.0.1:28961';

function sql(query: string): string {
  return execFileSync('docker', ['exec', PG, 'psql', '-U', 'omnira', '-d', DB, '-tA', '-c', query], { encoding: 'utf8' }).trim();
}

async function login(page: Page, email: string) {
  await page.goto('/login');
  await page.getByLabel('E-mail').fill(email);
  await page.getByRole('button', { name: /Entrar/ }).click();
  await page.waitForURL('/inbox', { timeout: 10_000 });
}

// A conversation the agent already holds: ticket actions are only ever offered to the conversation's assignee.
function holdConversation() {
  sql(`INSERT INTO contacts(id,tenant_id,display_name,phone_e164)
       VALUES ('${HELD.contact}','${TENANT}','${HELD.name}','+5511944443333') ON CONFLICT DO NOTHING`);
  sql(`INSERT INTO conversations(id,tenant_id,contact_id,channel_connection_id,status,assigned_to_user_id)
       VALUES ('${HELD.conv}','${TENANT}','${HELD.contact}','c0000000-0000-0000-0000-00000000c001','open','${AGENT.id}')
       ON CONFLICT DO NOTHING`);
}

// The inbox workspace lists conversations as list-item buttons; the context pane hosts the TicketPanel.
async function openConversation(page: Page, contactName: string) {
  await page.goto('/inbox');
  const row = conversationRow(page, contactName);
  await expect(row).toBeVisible();
  await row.click();
  // the attendance details (context pane) open on demand from the chat header
  await page.getByRole('button', { name: 'Abrir detalhes do atendimento' }).click();
  await expect(page.getByRole('heading', { name: 'Chamado', exact: true })).toBeVisible({ timeout: 10_000 });
}

// The ticket actions live in the "Chamado" region of the attendance details; the drawer's own "Fechar" (close) is not one.
async function expectNoTicketMutation(page: Page) {
  const panel = page.getByRole('region', { name: 'Chamado', exact: true });
  await expect(panel).toBeVisible();
  await expect(panel.getByPlaceholder('Descrição do chamado...')).toHaveCount(0);
  await expect(panel.getByRole('button', { name: 'Abrir chamado', exact: true })).toHaveCount(0);
  await expect(panel.getByRole('button', { name: 'Abrir', exact: true })).toHaveCount(0);
  await expect(panel.getByRole('button', { name: 'Trabalhando' })).toHaveCount(0);
  await expect(panel.getByRole('button', { name: 'Resolvido' })).toHaveCount(0);
  await expect(panel.getByRole('button', { name: 'Fechar', exact: true })).toHaveCount(0);
  await expect(page.getByRole('alert')).toHaveCount(0);
}

// PRODUCT.6-B: these tests used to prove MockCRMConnector create/update/close
// "succeeded" — that was only ever proof of legacy in-memory-mock behavior,
// never proof of durable ticket persistence (see docs/delivery, PRODUCT.6-B
// human gate). No real ERP ticketing connector is wired into any tenant
// today, so the honest, correct behavior is that the panel refuses to offer
// ticket mutation at all. These tests now prove containment/honesty instead.
test.describe('TicketPanel — PRODUCT.6-B: containment sem conector ERP real', () => {
  test('operador: painel mostra indisponibilidade honesta e nunca oferece criar/atualizar/fechar chamado', async ({ page }) => {
    // Unassigned, the panel only says to claim first (nothing to offer to someone who does not hold the conversation).
    await login(page, AGENT.email);
    await openConversation(page, 'Maria Souza');
    await expect(page.getByText('Sem chamado por enquanto. Assuma a conversa se quiser abrir um.')).toBeVisible({ timeout: 10_000 });
    await expectNoTicketMutation(page);

    // Held by the agent, on a tenant with no ticketing connector: there is no ticket to link, the panel says so plainly,
    // and still offers nothing (the backend refusal of a direct create is the next test).
    holdConversation();
    await openConversation(page, HELD.name);
    await expect(page.getByRole('region', { name: 'Chamado', exact: true }).getByText('Não há chamado ativo nesta conversa para vincular ao ERP.')).toBeVisible({ timeout: 10_000 });
    await expectNoTicketMutation(page);
  });

  test('backend: mutação direta de chamado é rejeitada mesmo contornando a UI', async ({ page, request }) => {
    // Since PRODUCT.6-M the create path checks, in this order: the request itself (400), who may act on the conversation
    // (403/404/409), and only then resolves the tenant's ticketing connector (503) — a connector, with its credential, is
    // never resolved for someone who may not act. So a request that would be legitimate in every other respect, on a
    // conversation the agent holds, is what proves the containment: it still gets 503 and nothing is created.
    holdConversation();
    await login(page, AGENT.email);
    const token = await page.evaluate(() => localStorage.getItem('token'));
    const tenantId = await page.evaluate(() => localStorage.getItem('tenantId'));
    const post = (conv: string, key?: string) => request.post(`${API_URL}/api/v1/tenants/${tenantId}/conversations/${conv}/ticket`, {
      headers: { Authorization: `Bearer ${token}`, ...(key ? { 'Idempotency-Key': key } : {}) },
      data: { selected_customer_external_id: '7001', subject: 'Tentativa de contornar containment', description: 'sem conector' },
    });

    const res = await post(HELD.conv, 'e2e-containment-1');
    expect(res.status()).toBe(503);
    expect(await res.text()).toContain('ticketing integration not configured for this tenant');
    expect(sql(`SELECT count(*) FROM tickets WHERE conversation_id='${HELD.conv}'`)).toBe('0');

    // An incomplete request is refused before anything else (no Idempotency-Key -> 400).
    expect((await post(HELD.conv)).status()).toBe(400);
  });

  test('R5.2: painel de atividade CRM aparece e não oferece criar atividade sem o vínculo com a empresa', async ({ page }) => {
    // Conversation whose contact is linked to a CRM contact (its own contact keeps the list row unambiguous).
    sql(`INSERT INTO contacts(id,tenant_id,display_name,phone_e164)
         VALUES ('${CRM_CONTACT.id}','${TENANT}','${CRM_CONTACT.name}','${CRM_CONTACT.phone}') ON CONFLICT DO NOTHING`);
    sql(`INSERT INTO conversations(id,tenant_id,contact_id,channel_connection_id,crm_contact_id,status)
         VALUES ('${CONV_WITH_CRM}','${TENANT}','${CRM_CONTACT.id}','c0000000-0000-0000-0000-00000000c001','${CRM_CONTACT_ID}','open')
         ON CONFLICT DO NOTHING`);

    await login(page, AGENT.email);
    await openConversation(page, CRM_CONTACT.name);

    await expect(page.getByRole('heading', { name: 'Atividade CRM' })).toBeVisible({ timeout: 5000 });
    // PRODUCT.7B1B (security correction): knowing that a company exists in the tenant's CRM does not prove it is THIS
    // conversation's company, so the create form is not offered at all until that link exists (it used to show a company
    // picker that the server then refused). The panel says why, and there is no way to create an activity.
    await expect(page.getByText('Criação de atividade indisponível até que o vínculo com a empresa do cliente seja estabelecido.')).toBeVisible();
    await expect(page.getByPlaceholder('Descrição da atividade...')).toHaveCount(0);
    await expect(page.getByRole('button', { name: 'Criar Atividade', exact: true })).toHaveCount(0);
  });
});
