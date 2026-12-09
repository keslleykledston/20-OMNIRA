import { mkdir } from 'node:fs/promises'
import path from 'node:path'
import { test, expect, type Page, type Route } from '@playwright/test'

// Fixtures are deliberately synthetic and visibly labelled. They exercise layout only; they are not application defaults or backend behavior.
const TENANT = '11111111-1111-1111-1111-111111111111'
const CONV = 'd0d0d0d0-0000-0000-0000-0000000000a1'
const SCREEN_DIR = process.env.COPILOT_SCREENSHOT_DIR || '/tmp/omnira-copilot-screens'
const now = '2026-12-01T12:00:00Z'
const ticket = { external_id: 'crm-28677', number: '28677', title: '[SINTÉTICO] Internet indisponível', status_code: '2', status_label: 'Em atendimento', assignee: '[SINTÉTICO] Atendente', updated_at: now, linked: true, active: true }

async function installApi(page: Page, scenario: 'contact' | 'group' = 'contact', copilotFlag = true, failing = false) {
  await page.addInitScript(([tenant, flag]) => {
    localStorage.setItem('token', 'fixture-token'); localStorage.setItem('tenantId', tenant); localStorage.setItem('sessionActive', 'true')
    localStorage.setItem('user', JSON.stringify({ id: 'agent-synthetic', name: '[SINTÉTICO] Agente' }))
    if (flag) localStorage.setItem('omnira.copilot.panel', '1')
  }, [TENANT, copilotFlag] as const)
  await page.route('**/api/v1/**', async (route: Route) => {
    const request = route.request(); const url = new URL(request.url()); const method = request.method()
    const endpoint = url.pathname.replace(`/api/v1/tenants/${TENANT}`, '')
    const conversation = { id: CONV, contact_name: '[SINTÉTICO] Ana Silva', contact_phone: '+550000000001', contact_id: 'contact-synthetic', conversation_kind: scenario === 'group' ? 'group' : 'customer_service', group_name: '[SINTÉTICO] Grupo Operação Norte', group_account_id: 'company-a', group_account_name: '[SINTÉTICO] Empresa Alfa', status: 'open', updated_at: now, created_at: now, assigned_to_user_id: 'agent-synthetic', assigned_to_name: '[SINTÉTICO] Agente', message_count: 3, last_message_preview: '[SINTÉTICO] Sem conexão desde ontem' }
    const response = (body: unknown, status = 200) => route.fulfill({ status, contentType: 'application/json', body: JSON.stringify(body) })
    if (endpoint.endsWith('/events') || endpoint.includes('/presence')) return route.abort()
    if (endpoint === `/inbox/conversations/${CONV}/routing`) return response({ conversation_id: CONV, status: 'open', queue: { id: 'q1', name: '[SINTÉTICO] Fila Suporte' }, sector: { id: 's1', name: '[SINTÉTICO] Suporte' }, assigned: { user_id: 'agent-synthetic', name: '[SINTÉTICO] Agente (você)' }, engine: { state: 'assigned', last_decision: 'assigned', episode: 1, step: 1, hops: 0, entered_queue_at: now }, sla: [], history: [] })
    if (url.pathname === '/api/v1/me/operations') return response([{ key: `m:${TENANT}`, tenant_id: TENANT, tenant_name: '[SINTÉTICO] Operação OMNIRA', acting: 'member' }])
    if (url.pathname === '/api/v1/tenants') return response([{ id: TENANT, legal_name: '[SINTÉTICO] Operação OMNIRA' }])
    if (endpoint.endsWith('/me/access')) return response({ permissions: ['conversation.read', 'conversation.claim', 'ticket.read', 'ticket.create', 'topic.read', 'topic.manage', 'service.read', 'service.update', 'service.create', 'contact.note', 'attendance.history', 'ai.assist'], role_key: 'tenant_agent' })
    if (method === 'GET' && endpoint === '/inbox/conversations') return response({ items: [conversation], has_more: false })
    if (method === 'GET' && endpoint === `/inbox/conversations/${CONV}`) return response(conversation)
    if (method === 'GET' && endpoint === `/inbox/conversations/${CONV}/messages`) return response({ items: [{ id: 'message-synthetic-1', conversation_id: CONV, direction: 'inbound', message_type: 'text', body: '[SINTÉTICO] Sem conexão desde ontem', status: 'received', created_at: now }], has_more: false })
    if (method === 'GET' && endpoint === `/conversations/${CONV}/service-session`) return response({ id: 'session-synthetic', protocol: 'AT-SINT-42', conversation_id: CONV, customer_id: 'company-a', status: 'in_progress', opened_at: now, closed_at: null, version: 1 })
    if (method === 'GET' && endpoint === '/contacts/contact-synthetic/service-context') return response({ contact_id: 'contact-synthetic', customers: [{ id: 'company-a', name: '[SINTÉTICO] Empresa Alfa', is_primary: true }, { id: 'company-b', name: '[SINTÉTICO] Empresa Beta' }, { id: 'company-c', name: '[SINTÉTICO] Empresa Gama' }], needs_customer_selection: false, selected_customer_id: 'company-a' })
    if (method === 'GET' && endpoint === '/service-tasks') return response({ items: [{ id: 'task-synthetic', title: '[SINTÉTICO] Verificar roteador', status: 'in_progress', priority: 'normal', overdue: false }] })
    if (method === 'GET' && endpoint === `/inbox/conversations/${CONV}/context-view`) return response({ analysis_state: 'ok', summary: '[SINTÉTICO] O contato relata falha de conexão. A equipe registrou uma verificação do roteador como próximo passo.', stale: false, coverage: { analyzed_message_count: 3, total_inbound_message_count: 3 }, topics: [{ topic_id: 'topic-synthetic', title: '[SINTÉTICO] Conexão instável', status: 'open', facts: [{ id: 'fact-synthetic', kind: 'need', text: '[SINTÉTICO] Cliente relata quedas desde ontem.', truth_level: 'ai_inferred', status: 'open', evidence_message_ids: ['message-synthetic-1'], created_at: now }] }], pending_actions: [], suggestions: [] })
    if (method === 'GET' && endpoint === `/inbox/conversations/${CONV}/topics`) return response({ items: [{ id: 'topic-synthetic', title: '[SINTÉTICO] Conexão instável', status: 'open', privacy_policy: 'public', source: 'agent', last_activity_at: now, ticket_count: 1 }] })
    if (failing && endpoint.startsWith(`/conversations/${CONV}/crm/tickets`)) return response({ code: 'crm_unavailable', error: 'crm_unavailable' }, 503)
    if (failing && method === 'GET' && endpoint === `/conversations/${CONV}/copilot/status`) return response({ state: 'disabled', modalities: [], video_on_demand: false })
    if (method === 'GET' && endpoint === `/conversations/${CONV}/crm/tickets`) return response({ state: 'ok', company: { id: 'company-a', name: '[SINTÉTICO] Empresa Alfa' }, items: [ticket, { ...ticket, external_id: 'crm-28678', number: '28678', linked: false, title: '[SINTÉTICO] Ajuste de cobrança', active: false, status_code: '5', status_label: 'Resolvido' }], page: Number(url.searchParams.get('page') || 1), page_size: 20, has_more: false, total: 2, q_scope: 'page', fetched_at: now, stale: false })
    if (method === 'GET' && endpoint === `/conversations/${CONV}/crm/tickets/${ticket.external_id}`) return response({ state: 'ok', ticket: { ...ticket, company: { id: 'company-a', name: '[SINTÉTICO] Empresa Alfa' }, description: '[SINTÉTICO] Cliente informa perda intermitente de conexão.', created_at: now, crm_url: null }, timeline: [{ id: 'event-synthetic', event_id: 'event-synthetic', type: 'ticket.created', author: '[SINTÉTICO] Agente', date: now, content: '[SINTÉTICO] Chamado criado após diagnóstico inicial.', is_private: true, attachments: [{ id: 'attachment-synthetic', name: '[SINTÉTICO] teste-conexao.pdf', mime: 'application/pdf', size: 2048 }] }], capabilities: { add_note: true, add_followup: true, attach: true, change_status: true, link: true }, fetched_at: now })
    if (method === 'GET' && endpoint === `/conversations/${CONV}/copilot/status`) return response({ state: 'ok', modalities: ['text'], video_on_demand: false })
    if (method === 'GET' && endpoint === `/conversations/${CONV}/copilot/session`) return response({ session_id: 'session-copilot-synthetic', company_id: 'company-a', messages: [], proposals: [] })
    if (method === 'POST' && endpoint === `/conversations/${CONV}/copilot/messages`) return response({ state: 'ok', message: { id: 'answer-synthetic', role: 'assistant', text: '[SINTÉTICO] Há um relato de falha e um chamado em atendimento. Próximo passo registrado: verificar o roteador.', created_at: now, uncertainty: 'partial', sources: [{ kind: 'message', ref: 'message-synthetic-1', label: '[SINTÉTICO] Mensagem de ontem', consulted_at: now, trust: 'reported' }, { kind: 'ticket', ref: ticket.external_id, label: '[SINTÉTICO] Chamado #28677', consulted_at: now, trust: 'proven' }] }, proposals: [{ id: 'proposal-synthetic', kind: 'reply_draft', state: 'proposed', company: { id: 'company-a', name: '[SINTÉTICO] Empresa Alfa' }, summary: '[SINTÉTICO] Informar que a equipe está verificando a conexão.', payload: { text: '[SINTÉTICO] Nossa equipe está verificando sua conexão e retornaremos com uma atualização.' }, payload_hash: 'synthetic-hash-1234567890', attachments: [], visibility: null, expires_at: '2026-12-01T13:00:00Z' }] })
    if (method === 'POST' && endpoint.endsWith('/proposals/proposal-synthetic/confirm')) return response({ proposal: { id: 'proposal-synthetic', kind: 'reply_draft', state: 'done', company: { id: 'company-a', name: '[SINTÉTICO] Empresa Alfa' }, summary: '[SINTÉTICO] Informar que a equipe está verificando a conexão.', payload: { text: '[SINTÉTICO] Nossa equipe está verificando sua conexão e retornaremos com uma atualização.' }, payload_hash: 'synthetic-hash-1234567890', attachments: [], visibility: null, expires_at: '2026-12-01T13:00:00Z' } })
    if (method === 'POST' || method === 'PATCH' || method === 'DELETE') return response({})
    return response({ items: [], has_more: false })
  })
}

async function shot(page: Page, name: string) {
  await mkdir(SCREEN_DIR, { recursive: true })
  await page.screenshot({ path: path.join(SCREEN_DIR, name), fullPage: false })
}

const VIEWPORTS = [{ width: 1920, height: 1080 }, { width: 1440, height: 900 }, { width: 1280, height: 800 }, { width: 1024, height: 768 }, { width: 390, height: 844 }]

for (const viewport of VIEWPORTS) {
  test(`Copilot workspace visual states ${viewport.width}x${viewport.height} (synthetic fixtures)`, async ({ page }) => {
    page.on('pageerror', (e) => { if (!/Network Error/.test(String(e))) console.log('PAGEERROR', String(e).slice(0, 300)) })
    await page.setViewportSize(viewport)
    await installApi(page)
    await page.goto('/inbox')
    const prefix = `${viewport.width}x${viewport.height}`
    const details = page.getByRole('button', { name: 'Abrir detalhes do atendimento' })
    const panel = page.getByTestId('copilot-panel')
    await expect(details.or(panel).first()).toBeVisible({ timeout: 20_000 })
    if (!(await panel.isVisible().catch(() => false))) await details.click()
    await expect(panel).toBeVisible({ timeout: 20_000 })
    await page.getByRole('tab', { name: 'Contexto' }).click()
    await shot(page, `${prefix}-contexto-normal.png`)
    if (viewport.width >= 1440) {
      await page.getByRole('button', { name: 'Expandir painel' }).click()
      await shot(page, `${prefix}-contexto-expandido.png`)
      await page.getByRole('button', { name: 'Recolher painel' }).click()
      await shot(page, `${prefix}-contexto-recolhido.png`)
      await page.getByRole('button', { name: 'Expandir OMNIRA Copilot' }).click()
    }
    await page.getByRole('tab', { name: 'Chamados' }).click()
    await expect(page.getByText('[SINTÉTICO] Internet indisponível').first()).toBeVisible()
    await shot(page, `${prefix}-chamados.png`)
    await page.getByRole('button', { name: /#28677/ }).click()
    await expect(page.getByText('[SINTÉTICO] Chamado criado após diagnóstico inicial.')).toBeVisible()
    await shot(page, `${prefix}-chamado-detalhe.png`)
    await page.getByRole('button', { name: '‹ Voltar à lista' }).click()
    await page.getByRole('tab', { name: 'Copiloto' }).click()
    await page.getByLabel('Assistência privada ao agente').fill('[SINTÉTICO] O que devo informar?')
    await page.getByRole('button', { name: 'Enviar pergunta ao Copiloto' }).click()
    await expect(page.getByText(/Há um relato de falha/)).toBeVisible()
    await expect(page.getByRole('region', { name: 'Proposta de ação' })).toBeVisible()
    await page.locator('[data-testid="copilot-panel"] [role="tabpanel"]').evaluate((node) => { node.scrollTop = node.scrollHeight })
    await shot(page, `${prefix}-copiloto.png`)
  })
}

test('Copilot workspace in a group conversation (synthetic fixtures)', async ({ page }) => {
  await page.setViewportSize({ width: 1920, height: 1080 })
  await installApi(page, 'group')
  await page.goto('/inbox')
  await expect(page.getByTestId('copilot-panel')).toBeVisible({ timeout: 20_000 })
  await expect(page.getByText('[SINTÉTICO] Grupo Operação Norte').first()).toBeVisible({ timeout: 20_000 })
  await shot(page, '1920x1080-grupo-sintetico.png')
})

// BEFORE: the panel with the flag off (the legacy ContextPane the flag keeps as the rollback).
for (const viewport of [{ width: 1440, height: 900 }, { width: 1024, height: 768 }]) {
  test(`Legacy context pane with the flag off ${viewport.width}x${viewport.height} (synthetic fixtures)`, async ({ page }) => {
    await page.setViewportSize(viewport)
    await installApi(page, 'contact', false)
    await page.goto('/inbox')
    await expect(page.getByTestId('copilot-panel')).toHaveCount(0)
    const details = page.getByRole('button', { name: 'Abrir detalhes do atendimento' })
    await page.waitForTimeout(1500)
    await page.locator('button[title="Detalhes do atendimento"]').first().click()
    await page.waitForTimeout(1200)
    await shot(page, `before-${viewport.width}x${viewport.height}-painel-legado.png`)
  })
}

// Error and secondary states (a reviewer could not see them in the first set): CRM down, Copilot disabled, company selector open, proposal confirmed.
test('Copilot workspace error states: CRM unavailable and Copilot disabled (synthetic fixtures)', async ({ page }) => {
  await page.setViewportSize({ width: 1440, height: 900 })
  await installApi(page, 'contact', true, true)
  await page.goto('/inbox')
  await expect(page.getByTestId('copilot-panel')).toBeVisible({ timeout: 20_000 })
  await page.getByRole('tab', { name: 'Chamados' }).click()
  await expect(page.getByText(/CRM indisponível/)).toBeVisible()
  await shot(page, '1440x900-erro-crm-indisponivel.png')
  await page.getByRole('tab', { name: 'Copiloto' }).click()
  await expect(page.getByText(/IA desabilitada/)).toBeVisible()
  await shot(page, '1440x900-erro-copiloto-desabilitado.png')
})

test('Copilot workspace: company selector open, and a confirmed proposal (synthetic fixtures)', async ({ page }) => {
  await page.setViewportSize({ width: 1440, height: 900 })
  await installApi(page)
  await page.goto('/inbox')
  await expect(page.getByTestId('copilot-panel')).toBeVisible({ timeout: 20_000 })
  await page.getByRole('button', { name: 'Trocar' }).click()
  await expect(page.getByRole('button', { name: 'Trocar' })).toHaveCount(0) // the selected-company line gave way to the company search
  await shot(page, '1440x900-seletor-de-empresa.png')
  await page.getByRole('tab', { name: 'Copiloto' }).click()
  await page.getByLabel('Assistência privada ao agente').fill('[SINTÉTICO] O que devo informar?')
  await page.getByRole('button', { name: 'Enviar pergunta ao Copiloto' }).click()
  await expect(page.getByRole('region', { name: 'Proposta de ação' })).toBeVisible()
  // the human confirmation is a native dialog that shows the whole content before anything runs
  let dialogText = ''
  page.once('dialog', (dialog) => { dialogText = dialog.message(); void dialog.accept() })
  await page.getByRole('button', { name: 'Confirmar' }).click()
  await expect(page.getByText('Concluída').first()).toBeVisible()
  expect(dialogText).toContain('[SINTÉTICO] Nossa equipe está verificando sua conexão')
  expect(dialogText).toContain('[SINTÉTICO] Empresa Alfa')
  await shot(page, '1440x900-proposta-confirmada.png')
})
