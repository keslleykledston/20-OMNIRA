import { mkdir } from 'node:fs/promises'
import path from 'node:path'
import { test, expect, type Page, type Route } from '@playwright/test'

// Synthetic fixtures, visibly labelled: they exercise the layout of the retention card only.
const TENANT = '11111111-1111-1111-1111-111111111111'
const SCREEN_DIR = process.env.COPILOT_SCREENSHOT_DIR || '/tmp/omnira-copilot-screens'
const DEFAULTS = { messages_days: 365, media_days: 180, copilot_private_days: 90, summaries_days: 365, media_analysis_days: 180, ai_cache_hours: 24, audit_days: 365 }

async function installApi(page: Page, erasure: boolean) {
  await page.addInitScript((tenant) => {
    localStorage.setItem('token', 'fixture-token'); localStorage.setItem('tenantId', tenant); localStorage.setItem('sessionActive', 'true')
    localStorage.setItem('user', JSON.stringify({ id: 'admin-synthetic', name: '[SINTÉTICO] Administrador' }))
  }, TENANT)
  await page.route('**/api/v1/**', async (route: Route) => {
    const url = new URL(route.request().url()); const method = route.request().method()
    const endpoint = url.pathname.replace(`/api/v1/tenants/${TENANT}`, '')
    const json = (body: unknown) => route.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify(body) })
    if (endpoint.endsWith('/events') || endpoint.includes('/presence')) return route.abort()
    if (url.pathname === '/api/v1/me/operations') return json([{ key: `m:${TENANT}`, tenant_id: TENANT, tenant_name: '[SINTÉTICO] Operação OMNIRA', acting: 'member' }])
    if (url.pathname === '/api/v1/tenants') return json([{ id: TENANT, legal_name: '[SINTÉTICO] Operação OMNIRA' }])
    if (endpoint.endsWith('/me/access')) return json({ permissions: ['tenant.read', 'tenant.manage'], role_key: 'tenant_admin' })
    if (endpoint.endsWith('/settings/inbox')) return json({ wait_warn_minutes: 30, wait_danger_minutes: 120 })
    if (method === 'GET' && endpoint === '/retention') return json({ policy: { ...DEFAULTS, enforcement_enabled: erasure }, configured: erasure, defaults: { ...DEFAULTS, enforcement_enabled: false }, categories: [], server_erasure_enabled: erasure, notice: 'Valores iniciais de produto, sujeitos à aprovação da política de privacidade e dos contratos aplicáveis. Esta configuração não declara conformidade com a LGPD.' })
    if (method === 'GET' && endpoint === '/retention/holds') return json({ holds: [{ id: 'h1', scope: 'conversation', conversation_id: 'd0d0d0d0-0000-0000-0000-0000000000a1', reason: '[SINTÉTICO] Processo de teste preservar', created_at: '2026-12-01T12:00:00Z' }] })
    if (method === 'GET' && endpoint === '/retention/runs') return json({ runs: [{ id: 'r1', kind: 'simulation', status: 'completed', report: {}, created_at: '2026-12-08T09:00:00Z' }, { id: 'r0', kind: 'execution', status: 'refused', report: { refused: 'server_switch_off' }, created_at: '2026-12-07T09:00:00Z' }] })
    if (method === 'POST' && endpoint === '/retention/simulate') return json({ id: 'r2', kind: 'simulation', status: 'completed', created_at: '2026-12-09T12:00:00Z', report: { messages: { past_retention: 1240, eligible: 1200, held: 40 }, media_files: { past_retention: 310, eligible: 310, held: 0 }, media_analysis: { past_retention: 96, eligible: 96, held: 0 }, summaries: { past_retention: 12, eligible: 12, held: 0 }, audit: { past_retention: 540, eligible: 540, held: 0, erasable: false }, copilot_private: { eligible_sessions_aged: 7, eligible_sessions_access_revoked: 2, protected_by_pending_proposal: 1, held: 1, eligible_messages: 36, eligible_proposals: 4, erasable: true } } })
    return route.fulfill({ status: 404, contentType: 'application/json', body: '{}' }) // the other settings cards are out of scope here and stay hidden
  })
}

async function shot(page: Page, name: string) {
  await mkdir(SCREEN_DIR, { recursive: true })
  await page.screenshot({ path: path.join(SCREEN_DIR, name), fullPage: true })
}

for (const viewport of [{ width: 1440, height: 900 }, { width: 390, height: 844 }]) {
  test(`Retention card ${viewport.width}x${viewport.height} (synthetic fixtures)`, async ({ page }) => {
    await page.setViewportSize(viewport)
    await installApi(page, false)
    await page.goto('/settings/general')
    const card = page.getByRole('heading', { name: 'Retenção de dados' })
    await expect(card).toBeVisible({ timeout: 20_000 })
    await expect(page.getByText(/o expurgo está desligado neste servidor/)).toBeVisible()
    await page.getByRole('button', { name: 'Simular expurgo' }).click()
    await expect(page.getByTestId('retention-report')).toContainText('1240')
    await expect(page.getByTestId('retention-report')).toContainText('(2 por acesso revogado)')
    await card.scrollIntoViewIfNeeded()
    await shot(page, `retention-${viewport.width}x${viewport.height}-server-off.png`)
  })
}

test('Retention card with erasure allowed asks for the typed confirmation (1440x900)', async ({ page }) => {
  await page.setViewportSize({ width: 1440, height: 900 })
  await installApi(page, true)
  await page.goto('/settings/general')
  const erase = page.getByRole('button', { name: 'Apagar agora' })
  await expect(erase).toBeVisible({ timeout: 20_000 })
  await expect(erase).toBeDisabled()
  await page.getByRole('textbox', { name: 'Confirmação', exact: true }).fill('ERASE_COPILOT_PRIVATE_MEMORY')
  await expect(erase).toBeEnabled()
  await shot(page, 'retention-1440x900-erasure-allowed.png')
})
