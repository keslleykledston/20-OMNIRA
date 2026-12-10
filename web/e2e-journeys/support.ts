import { execFileSync } from 'node:child_process';
import { expect, type APIResponse, type Browser, type Page } from '@playwright/test';

// Helpers of the journeys (scripts/e2e-journeys.sh exports E2E_*). Sign-in is ALWAYS the real one (Keycloak form -> OIDC code flow -> the
// API's own session cookie); API calls go through the browser's request context, i.e. the same cookie and the web app's /api proxy.
import { assertDisposableTarget } from './guard';

assertDisposableTarget(process.env);

export const env = {
  base: process.env.E2E_BASE_URL ?? '',
  kc: process.env.E2E_KC_URL ?? '',
  ctl: process.env.E2E_CTL_URL ?? '',
  crm: process.env.E2E_CRM_URL ?? '',
  crmToken: process.env.E2E_CRM_TOKEN ?? '',
  ta: process.env.E2E_TA ?? '',
  tb: process.env.E2E_TB ?? '',
  hub: process.env.E2E_HUB ?? '',
  pg: process.env.E2E_PG ?? '',
  run: process.env.E2E_RUN ?? '',
};

export type Who = 'ADMINA' | 'AGENT1' | 'AGENT2' | 'ADMINB' | 'HUBAGENT' | 'OUTSIDER' | 'OPERATOR';
export const person = (w: Who) => ({ email: process.env[`E2E_${w}_EMAIL`]!, pw: process.env[`E2E_${w}_PW`]!, id: process.env[`E2E_${w}_ID`]! });

export async function signIn(page: Page, who: Who) {
  const p = person(who);
  await page.goto('/login', { waitUntil: 'commit' });
  // With OIDC as the only method the login page may hand over to Keycloak by itself; otherwise the person presses "Continuar com SSO".
  // A DOM click (not locator.click): Playwright's click waits for the navigation it starts to reach "load", which Keycloak's page can take minutes to fire on a loaded host.
  const sso = page.getByRole('button', { name: 'Continuar com SSO' });
  const atKc = page.waitForURL((u) => u.origin === env.kc, { waitUntil: 'commit', timeout: 90_000 });
  await Promise.race([atKc, sso.waitFor({ timeout: 90_000 }).then(() => sso.evaluate((b: HTMLElement) => b.click())).catch(() => {})]);
  await atKc;
  await page.locator('#username').fill(p.email, { timeout: 60_000 });
  await page.locator('#password').fill(p.pw);
  await page.locator('#kc-login').evaluate((b: HTMLElement) => b.click());
  await page.waitForURL((u) => u.origin === env.base && !u.pathname.startsWith('/login'), { timeout: 60_000, waitUntil: 'commit' });
  return p;
}

/** A browser context already signed in through Keycloak. */
export async function session(browser: Browser, who: Who) {
  const ctx = await browser.newContext({ baseURL: env.base });
  const page = await ctx.newPage();
  await signIn(page, who);
  return { ctx, page, api: apiOf(page), me: person(who) };
}

export type Api = ReturnType<typeof apiOf>;
export function apiOf(page: Page) {
  const call = async (method: string, path: string, data?: unknown, headers: Record<string, string> = {}): Promise<{ status: number; body: any; res: APIResponse }> => {
    const res = await page.request.fetch(`/api/v1${path}`, {
      method,
      headers: { Origin: env.base, ...(data !== undefined ? { 'content-type': 'application/json' } : {}), ...headers },
      data: data === undefined ? undefined : JSON.stringify(data),
      failOnStatusCode: false,
    });
    const text = await res.text();
    let body: any = text;
    try { body = JSON.parse(text); } catch { /* not json */ }
    return { status: res.status(), body, res };
  };
  return {
    get: (p: string, h?: Record<string, string>) => call('GET', p, undefined, h),
    post: (p: string, d?: unknown, h?: Record<string, string>) => call('POST', p, d ?? {}, h),
    put: (p: string, d?: unknown, h?: Record<string, string>) => call('PUT', p, d ?? {}, h),
    patch: (p: string, d?: unknown, h?: Record<string, string>) => call('PATCH', p, d ?? {}, h),
    del: (p: string, h?: Record<string, string>) => call('DELETE', p, undefined, h),
  };
}

/** The simulators' control port (never the providers themselves). */
export async function ctl(path: string, body: unknown = {}): Promise<any> {
  const r = await fetch(`${env.ctl}${path}`, { method: 'POST', headers: { 'content-type': 'application/json' }, body: JSON.stringify(body) });
  return r.json();
}

/** READ-ONLY evidence from the throwaway database (owner role, only to observe; every action of a journey goes through the API). */
export function sql(query: string): string {
  if (!/^jrn-\d+$/.test(env.run) || env.pg !== `${env.run}-pg`) throw new Error('not the throwaway database of scripts/e2e-journeys.sh');
  if (!/^\s*(SELECT|WITH)\b/i.test(query)) throw new Error('evidence queries are read-only');
  return execFileSync('docker', ['exec', env.pg, 'psql', '-U', 'omnira', '-d', 'journeys', '-X', '-At', '-v', 'ON_ERROR_STOP=1', '-c', `BEGIN READ ONLY; ${query}; COMMIT;`], { encoding: 'utf8' })
    .split('\n').filter((l) => l !== 'BEGIN' && l !== 'COMMIT').join('\n').trim();
}

export async function eventually<T>(what: string, fn: () => Promise<T> | T, ok: (v: T) => boolean, ms = 20_000): Promise<T> {
  const until = Date.now() + ms;
  let last: T;
  for (;;) {
    last = await fn();
    if (ok(last)) return last;
    if (Date.now() > until) throw new Error(`timed out waiting for ${what}: ${JSON.stringify(last).slice(0, 400)}`);
    await new Promise((r) => setTimeout(r, 300));
  }
}

export const T = (tenant: string) => `/tenants/${tenant}`;
export const phoneJid = (e164digits: string) => `${e164digits}@c.us`;
export { expect };
