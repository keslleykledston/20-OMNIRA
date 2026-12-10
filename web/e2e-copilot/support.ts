import { execFileSync } from 'node:child_process';
import fs from 'node:fs';
import { expect, type Page } from '@playwright/test';
import { ctl, env, person, sql } from '../e2e-journeys/support';

export * from '../e2e-journeys/support';

/**
 * Controlled STATE CHANGES the real API has no door for (the platform token budget, aging a proposal). Owner role, ONLY on the throwaway database of
 * scripts/e2e-journeys.sh --copilot (same run-marker check as the read-only evidence helper). Every journey action itself goes through the API/UI.
 */
export function setup(statement: string): string {
  if (!/^jrn-\d+$/.test(env.run) || env.pg !== `${env.run}-pg`) throw new Error('not the throwaway database of scripts/e2e-journeys.sh');
  return execFileSync('docker', ['exec', '-i', env.pg, 'psql', '-U', 'omnira', '-d', 'journeys', '-X', '-q', '-At', '-v', 'ON_ERROR_STOP=1'], { input: statement, encoding: 'utf8' }).trim();
}

export const geminiScript = (replies: unknown[]) => ctl('/gemini/script', { replies });
export const geminiRequests = async (): Promise<any[]> => (await fetch(`${env.ctl}/gemini/requests`, { method: 'POST', body: '{}' })).json();
export const geminiReset = () => ctl('/gemini/reset');

/** The Copilot panel flags are per-browser opt-ins of the web app (localStorage). `delegated` also opts into the Hub-delegated Copilot (the tab still has to enter the instance through the UI). */
export async function enableCopilotPanel(page: Page, opts: { delegated?: boolean } = {}) {
  await page.addInitScript((o) => {
    localStorage.setItem('omnira.copilot.panel', '1');
    if (o.delegated) localStorage.setItem('omnira.copilot.delegated', '1');
  }, opts);
}

/** The Hub agent works INSIDE an instance the way a person does: Conversas > the instance of the Hub in the operations list > the conversation. */
export async function enterInstanceAndOpen(page: Page, instanceName: string, contactName: string) {
  await page.goto('/inbox');
  // the operations rail: one button per operation, named "<operation>, <how it is attended>, <counters>"
  await page.getByRole('button', { name: new RegExp(instanceName) }).first().click({ timeout: 30_000 });
  await page.getByText(contactName).first().click({ timeout: 30_000 });
}

const SHOTS = process.env.COPILOT_SHOTS_DIR ?? `${process.env.E2E_OUT ?? '/tmp'}/screens`;
export async function shot(page: Page, name: string) {
  fs.mkdirSync(SHOTS, { recursive: true });
  await page.screenshot({ path: `${SHOTS}/${name}.png`, fullPage: false });
}

/** Panel > tab "Copiloto" of the conversation, in the real browser. */
export async function openCopilotTab(page: Page, conv: string | null) {
  if (conv) await page.goto(`/inbox?conversation_id=${conv}`);
  const panel = page.getByTestId('copilot-panel');
  const details = page.getByRole('button', { name: 'Abrir detalhes do atendimento' });
  await expect(details.or(panel).first()).toBeVisible({ timeout: 30_000 });
  // the panel is inline on desktop once the server admits it (a delegated agent waits for that answer); only without it the details button is the way in
  if (!(await panel.waitFor({ state: 'visible', timeout: 15_000 }).then(() => true, () => false))) {
    // a narrow desktop row starts with the rail: expanding it floats the panel over the conversation; on a phone the details button opens the drawer
    const expand = page.getByRole('button', { name: 'Expandir OMNIRA Copilot' });
    if (await expand.isVisible().catch(() => false)) await expand.click();
    else await details.click();
  }
  await expect(panel).toBeVisible({ timeout: 20_000 });
  await page.getByRole('tab', { name: 'Copiloto' }).click();
  return panel;
}

export async function crmCreateTicket(companyId: string, name: string, content = 'criado pela jornada (fake CRM)'): Promise<string> {
  const r = await fetch(`${env.crm}/api/support/tickets`, { method: 'POST', headers: { 'content-type': 'application/json', authorization: `Bearer ${env.crmToken}` }, body: JSON.stringify({ companyId, name, content }) });
  expect(r.status).toBe(201);
  return String((await r.json()).ticket.id);
}

/**
 * The operator tool of the harness (hubctl): the same calls scripts/e2e-journeys.sh makes to seed the Hub's contract and grants. ONLY on the throwaway stack (same run-marker
 * check as `setup`). It is how a journey puts the Hub agent's grant in the state it needs (keys the Access panel has no mode for, such as copilot.use or group.read, or the state
 * after another journey revoked it); everything the journey then DOES goes through the UI/API.
 */
export function hubctl(...args: string[]): string {
  if (!/^jrn-\d+$/.test(env.run) || env.pg !== `${env.run}-pg`) throw new Error('not the throwaway database of scripts/e2e-journeys.sh');
  const bin = process.env.E2E_HUBCTL;
  const db = process.env.E2E_APPDB;
  if (!bin || !db) throw new Error('E2E_HUBCTL / E2E_APPDB are not set (scripts/e2e-journeys.sh --copilot exports them)');
  return execFileSync(bin, ['--operator', 'e2e-journeys', ...args], { env: { ...process.env, OMNIRA_DATABASE_URL: db }, encoding: 'utf8' }).trim();
}

/** The keys of the harness's `copiloto` preset (internal/hub/provisioning ServingPresets). */
export const COPILOT_PRESET_KEYS = ['conversation.read', 'conversation.claim', 'conversation.reply', 'media.read', 'contact.read', 'ticket.read', 'ticket.create', 'ticket.update', 'service.read', 'copilot.use'];

/** Puts the Hub agent's grant on company A (contract ceiling + grant) at the copiloto preset plus `extra` keys, reviving it when another journey revoked it. Idempotent. */
export function setHubAgentKeys(extra: string[] = []) {
  const keys = [...COPILOT_PRESET_KEYS, ...extra].join(',');
  const agent = person('HUBAGENT').email;
  hubctl('serving', 'ceiling', '--hub', env.hub, '--tenant', env.ta, '--keys', keys);
  hubctl('grant', 'add', '--hub', env.hub, '--tenant', env.ta, '--email', agent, '--reply', '--renew');
  hubctl('serving', 'grant', '--hub', env.hub, '--tenant', env.ta, '--email', agent, '--keys', keys);
}

/**
 * The Hub agent opens one conversation of an operation from the workspace's unified list "Todas as operações" (what every operation holds, one list, each row labelled with its
 * operation); the click hands the conversation to its operation without a reload. `title` is the contact or group name; `operation` the operation's name as the row labels it.
 */
export async function openFromUnifiedList(page: Page, title: string, operation: string) {
  await page.goto('/inbox?visao=todas');
  const row = page.getByRole('button', { name: new RegExp(`${title}, .*${operation}`) }).first();
  for (const tab of ['Em andamento', 'Aguardando']) {
    await page.getByRole('tab', { name: tab }).click({ timeout: 30_000 });
    if (await row.waitFor({ timeout: 8_000 }).then(() => true, () => false)) {
      await row.click();
      return;
    }
  }
  throw new Error(`"${title}" of ${operation} is in neither list of "Todas as operações"`);
}

export { sql };
