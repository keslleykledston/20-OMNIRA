import { execFileSync } from 'node:child_process';
import fs from 'node:fs';
import { expect, type Page } from '@playwright/test';
import { ctl, env, sql } from '../e2e-journeys/support';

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
  await page.getByText(instanceName, { exact: false }).first().click({ timeout: 30_000 });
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
  if (!(await panel.isVisible().catch(() => false))) await details.click();
  await expect(panel).toBeVisible({ timeout: 20_000 });
  await page.getByRole('tab', { name: 'Copiloto' }).click();
  return panel;
}

export async function crmCreateTicket(companyId: string, name: string, content = 'criado pela jornada (fake CRM)'): Promise<string> {
  const r = await fetch(`${env.crm}/api/support/tickets`, { method: 'POST', headers: { 'content-type': 'application/json', authorization: `Bearer ${env.crmToken}` }, body: JSON.stringify({ companyId, name, content }) });
  expect(r.status).toBe(201);
  return String((await r.json()).ticket.id);
}

export { sql };
