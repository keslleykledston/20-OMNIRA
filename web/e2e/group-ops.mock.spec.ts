import { test, expect, Page } from '@playwright/test';

// Group operations F2-UI / F4 (ADR-0062) in a real browser with the API MOCKED (page.route): the built SPA only, never a database, NATS or WAHA.
// Tabs Todos | Individuais | Grupos, server counters, a group without session actions, a group without company, keyboard and narrow screens.
// Every name and number below is a fixture, not real data.

const TENANT = '11111111-1111-1111-1111-111111111111';
const GROUP = 'aaaaaaaa-0000-0000-0000-0000000000g1';
const PRIVATE = 'bbbbbbbb-0000-0000-0000-0000000000p1';
const NOW = '2026-12-20T12:00:00Z';
const COMMUNITY = 'cccccccc-0000-4000-8000-0000000000c1';
const GROUP2 = 'aaaaaaaa-0000-0000-0000-0000000000g2';

const CAPS_GROUP = { can_claim: false, can_transfer: false, can_finalize: false, session_lifecycle: false, can_triage: true, erp_enabled: false };
const CAPS_PRIVATE = { can_claim: true, can_transfer: true, can_finalize: true, session_lifecycle: true, can_triage: false, erp_enabled: true };

const group = { id: GROUP, conversation_kind: 'group', group_name: 'Grupo Sem Empresa', contact_name: '', contact_phone: '', status: 'open', created_at: NOW, updated_at: NOW, last_message_at: NOW, last_message_direction: 'inbound', last_message_preview: 'alguém pode me ajudar?', unread_count: 99, unread_capped: true, capabilities: CAPS_GROUP, message_count: 12 };
const individual = { id: PRIVATE, conversation_kind: 'customer_service', contact_id: 'c1', contact_name: 'Maria Souza', contact_phone: '+5511988887777', status: 'open', created_at: NOW, updated_at: NOW, last_message_at: NOW, last_message_direction: 'inbound', last_message_preview: 'preciso de ajuda', unread_count: 2, capabilities: CAPS_PRIVATE };

const COUNTS = { unit: 'distinct_conversations', scope: 'caller_visible_open_conversations', features: { unread: true, reply_obligations: true }, views: { all: { unread_conversations: 2, open_reply_obligation_groups: 1 }, group: { unread_conversations: 1, open_reply_obligation_groups: 1 }, private: { unread_conversations: 1, open_reply_obligation_groups: 0 } } };

async function setup(page: Page, opts: { viewsEnabled?: boolean; subjects?: Record<string, unknown>[]; posts?: { url: string; body: unknown }[]; erp?: boolean; copilot?: Record<string, unknown>[]; communities?: boolean; listCalls?: Record<string, string>[] } = {}) {
  const views: string[] = [];
  const calls: string[] = [];
  const viewsEnabled = opts.viewsEnabled ?? true;
  await page.addInitScript((t) => {
    localStorage.setItem('token', 'mock-token');
    localStorage.setItem('tenantId', t);
    localStorage.setItem('sessionActive', 'true');
    localStorage.setItem('user', JSON.stringify({ id: 'u1', email: 'agent@example.test', name: 'Atendente' }));
    localStorage.setItem('omnira.copilot.size', 'collapsed');
  }, TENANT);
  await page.route('**/api/v1/**', async (route) => {
    const req = route.request();
    const url = new URL(req.url());
    const p = url.pathname.replace('/api/v1/tenants/' + TENANT, '');
    const json = (body: unknown, status = 200) => route.fulfill({ status, contentType: 'application/json', body: JSON.stringify(body) });
    calls.push(`${req.method()} ${p}`);
    if (url.pathname === '/api/v1/tenants') return json([{ id: TENANT, legal_name: 'ISP Teste' }]);
    if (p.endsWith('/events') || p.includes('/presence')) return route.abort();
    if (p.endsWith('/me/access')) return json({ permissions: ['conversation.claim', 'conversation.transfer', 'conversation.finalize', 'service.read', 'service.create', 'ticket.read', 'group.read', ...(opts.subjects || opts.copilot ? ['service.update', 'service.close'] : [])], role_key: 'tenant_agent' });
    if (opts.erp) {
      const on = { enabled: true };
      if (p.endsWith('/erp/capabilities')) return json({ enabled: true, company: { state: 'resolved' }, capabilities: { list: on, detail: on, create: on, link_existing: on, comment: on, attach: on, edit_status: on, edit_fields: { enabled: false, reason: 'not_supported_by_adapter' }, open_in_erp: { enabled: false, reason: 'not_configured' } }, list_scopes: { company: on, group: on, subject: on } });
      if (p.endsWith('/erp/tickets')) return json({ scope: url.searchParams.get('scope'), state: 'ok', items: [{ external_id: '100', title: 'Link fora do ar', status_code: 'open', status_label: 'Aberto', linked: true, linked_elsewhere: false, service_case_id: 's1' }], has_more: false, total: 1, cached: false, last_synced_at: NOW });
      if (p.endsWith('/erp/preview')) { opts.posts?.push({ url: p, body: req.postDataJSON() }); return json({ action: 'followup', destination: { external_ticket_id: '100', status_label: 'Aberto', service_case_id: 's1' }, comment: { content: 'Mensagens da conversa:\n[20/12 09:00] Rafael: alguém pode me ajudar?', chars: 60, private: true, visibility: 'internal', author: { name: 'Atendente' } }, messages: [{ message_id: 'm1', direction: 'inbound', kind: 'text', created_at: NOW, text_chars: 22 }], files: [], total_file_bytes: 0, confirmation_token: 'tok-e2e', expires_at: new Date(Date.now() + 600_000).toISOString() }); }
      if (p.endsWith('/erp/followup')) { opts.posts?.push({ url: p, body: req.postDataJSON() }); return json({ outcome: 'sent', attempt_id: 'a1', external_ticket_id: '100', followup_id: 'fu1', private: true, message_count: 1, attachment_count: 0, replayed: false, files: [] }); }
    }
    if (opts.copilot) {
      if (p.endsWith('/copilot/suggestions')) return json({ items: opts.copilot });
      if (p.endsWith('/accept')) {
        opts.posts?.push({ url: p, body: req.postDataJSON() });
        opts.copilot = [];
        return json({ suggestion: { id: 'sg1', status: 'accepted' }, applied: {}, draft: { kind: 'reply_draft', text: 'Olá, já estamos verificando o seu link.' } });
      }
    }
    if (opts.subjects) {
      if (p.endsWith(`/${GROUP}/subjects`)) return json({ items: opts.subjects });
      if (p.endsWith('/evidence') && req.method() === 'POST') { opts.posts?.push({ url: p, body: req.postDataJSON() }); return json({ service_case_id: 's2', message_id: 'm1', relation: 'evidence', created_at: NOW, message_created_at: NOW, direction: 'inbound' }, 201); }
      if (p.endsWith('/messages/m1/subjects')) return json({ items: [] });
      if (p.includes('/service-cases/') && p.endsWith('/status') && req.method() === 'POST') {
        opts.posts?.push({ url: p, body: req.postDataJSON() });
        const id = p.split('/service-cases/')[1].split('/')[0];
        opts.subjects = opts.subjects.map((x) => (x.id === id ? { ...x, status: 'resolved', version: 6 } : x));
        return json({ id, status: 'resolved' });
      }
    }
    if (opts.communities && p === '/inbox/communities/summary') {
      const line = (id: string | null, name: string, groups: number) => ({ community_id: id, name, groups, unread_groups: 0, open_obligation_groups: 0, last_activity_at: NOW });
      return json({ unit: 'distinct_group_conversations', scope: 'caller_visible_open_groups', total_groups: 2, total_unread_groups: 1, total_open_obligation_groups: 0, groups_in_more_than_one_community: 0, communities: [line(COMMUNITY, 'Clientes Norte', 1)], without_community: line(null, '', 1) });
    }
    if (p === '/inbox/conversations') {
      const view = url.searchParams.get('view') ?? '';
      views.push(view);
      opts.listCalls?.push(Object.fromEntries(url.searchParams.entries()));
      const cid = url.searchParams.get('community_id');
      const groups = opts.communities ? (cid === COMMUNITY ? [{ ...group, group_name: 'Grupo Norte', open_reply_obligations: 3 }] : cid === 'none' ? [group] : [{ ...group, id: GROUP2, group_name: 'Grupo Norte', open_reply_obligations: 3 }, group]) : [group];
      const items = !viewsEnabled ? [group, individual] : view === 'group' ? groups : view === 'private' ? [individual] : [...groups, individual];
      return json({ items, has_more: false, count: items.length, limit: 100, views_enabled: viewsEnabled });
    }
    if (p === '/inbox/counts') return json(COUNTS);
    if (p === `/inbox/conversations/${GROUP}`) return json(group);
    if (p === `/inbox/conversations/${PRIVATE}`) return json(individual);
    if (p.endsWith(`/${GROUP}/reply-obligations`)) return json({ items: [{ id: 'o1', conversation_id: GROUP, status: 'open', reopen_count: 0, version: 1, created_at: NOW, updated_at: NOW, note: 'Cliente pediu retorno' }] });
    if (p.endsWith('/read')) return json({ conversation_id: GROUP, last_read_message_id: 'm1', last_read_at: NOW, advanced: true });
    if (p.endsWith('/messages')) return json({ items: [{ id: 'm1', conversation_id: p.includes(GROUP) ? GROUP : PRIVATE, direction: 'inbound', message_type: 'text', body: 'alguém pode me ajudar?', status: 'received', created_at: NOW, author_name: 'Rafael' }], has_more: false });
    if (p.endsWith('/ticket')) return json({ local_ticket_id: 'lt-1', linked: false });
    if (p.endsWith('/service-session')) return json({ error: 'none' }, 404);
    if (p.endsWith('/crm/companies') || p.endsWith('/topics') || p.endsWith('/ambiguities')) return json({ items: [] });
    return json({ error: 'not mocked' }, 404);
  });
  return { views, calls };
}

test('as abas mandam a view, mostram contadores do servidor e andam pelo teclado', async ({ page }) => {
  const { views } = await setup(page);
  await page.goto('/inbox');
  const tablist = page.getByRole('tablist', { name: 'Tipo de conversa' });
  await expect(tablist).toBeVisible();
  await expect(tablist.getByRole('tab', { name: /Todos/ })).toHaveAttribute('aria-selected', 'true');
  await expect(tablist.getByRole('tab', { name: /Grupos/ })).toHaveAccessibleName(/1 conversa com novidade/);
  // unread badge on the group row: text "99+", not only a color
  await expect(page.getByLabel('Mais de 99 mensagens não lidas')).toHaveText('99+');
  // keyboard: arrows move the selection and the list is read again with the new view
  await tablist.getByRole('tab', { name: /Todos/ }).focus();
  await page.keyboard.press('ArrowRight');
  await expect(tablist.getByRole('tab', { name: /Individuais/ })).toHaveAttribute('aria-selected', 'true');
  await expect(tablist.getByRole('tab', { name: /Individuais/ })).toBeFocused();
  await expect(page.getByText('Maria Souza').first()).toBeVisible();
  await expect(page.getByRole('listitem').filter({ hasText: 'Grupo Sem Empresa' })).toHaveCount(0);
  await page.keyboard.press('End');
  await expect(tablist.getByRole('tab', { name: /Grupos/ })).toHaveAttribute('aria-selected', 'true');
  await expect(page.getByRole('listitem').filter({ hasText: 'Grupo Sem Empresa' })).toHaveCount(1);
  expect(views).toContain('private');
  expect(views).toContain('group');
});

test('grupo sem política de sessão: sem Assumir/Transferir/Finalizar, empresa ausente e ERP explicado', async ({ page }) => {
  await setup(page);
  await page.goto('/inbox');
  await page.getByRole('tab', { name: /Grupos/ }).click();
  await page.getByText('Grupo Sem Empresa').first().click();
  await expect(page.getByText('Grupo monitorado').first()).toBeVisible();
  await expect(page.getByText('Sem empresa vinculada').first()).toBeVisible();
  await expect(page.getByText(/ainda não está vinculado a uma empresa/)).toBeVisible();
  await expect(page.getByRole('button', { name: 'Assumir', exact: true })).toHaveCount(0);
  await expect(page.getByRole('button', { name: 'Transferir', exact: true })).toHaveCount(0);
  await expect(page.getByRole('button', { name: /Finalizar/ })).toHaveCount(0);
  await expect(page.getByText('Aguardando resposta').first()).toBeVisible();
  await expect(page.getByRole('button', { name: 'Resolver resposta pendente' })).toBeVisible();
  await expect(page.getByRole('button', { name: /Marcar: precisa de resposta/ })).toBeVisible();
});

test('conversa individual mantém as ações de atendimento', async ({ page }) => {
  await setup(page);
  await page.goto('/inbox');
  await page.getByRole('tab', { name: /Individuais/ }).click();
  await page.getByText('Maria Souza').first().click();
  const region = page.getByRole('region', { name: 'Atendimento', exact: true });
  await expect(region.getByRole('button', { name: 'Transferir', exact: true })).toBeVisible();
  await expect(region.getByRole('button', { name: 'Finalizar atendimento' })).toBeVisible();
});

test('com as visões desligadas a tela fica como antes: sem abas e sem view na requisição', async ({ page }) => {
  const { views } = await setup(page, { viewsEnabled: false });
  await page.goto('/inbox');
  await expect(page.getByText('Maria Souza').first()).toBeVisible();
  await expect(page.getByRole('tablist', { name: 'Tipo de conversa' })).toHaveCount(0);
  await expect(page.getByLabel(/não lidas/)).toHaveCount(0);
  expect(views.every((v) => v === '')).toBe(true);
});

test('celular: abas na coluna única, sem rolagem horizontal', async ({ page }) => {
  await page.setViewportSize({ width: 390, height: 800 });
  await setup(page);
  await page.goto('/inbox');
  // on a phone the conversation opens over the list: go back to it
  await page.getByRole('button', { name: 'Voltar' }).click();
  await expect(page.getByRole('tablist', { name: 'Tipo de conversa' })).toBeVisible();
  const overflow = await page.evaluate(() => document.documentElement.scrollWidth > document.documentElement.clientWidth);
  expect(overflow).toBe(false);
});

const SUBJECT = (id: string, over: Record<string, unknown> = {}) => ({ id, case_number: `OC-${id}`, title: `Assunto ${id}`, status: 'open', priority: 'normal', opened_at: NOW, reopen_count: 0, version: 5, evidence_count: 1, open_reply_obligations: 0, sla: { state: 'none', reason: 'no_policy' }, ...over });

test('assuntos do grupo: SLA em texto, resolver um não mexe no outro e vincular mensagem a um assunto', async ({ page }) => {
  const posts: { url: string; body: unknown }[] = [];
  await setup(page, { subjects: [SUBJECT('s1', { sla: { state: 'at_risk', sla_due_at: NOW } }), SUBJECT('s2')], posts });
  await page.goto('/inbox');
  await page.getByRole('tab', { name: /Grupos/ }).click();
  await page.getByText('Grupo Sem Empresa').first().click();
  const s1 = page.getByRole('listitem').filter({ hasText: 'Assunto s1' });
  await expect(s1.getByText(/SLA: Em risco/)).toBeVisible();
  await expect(page.getByRole('listitem').filter({ hasText: 'Assunto s2' }).getByText(/SLA:/)).toHaveCount(0);
  // resolve s1: the "also close pending replies" box starts unticked
  await page.getByRole('button', { name: 'Resolver assunto OC-s1' }).click();
  const form = page.getByRole('form', { name: 'Resolver OC-s1' });
  await expect(form.getByRole('checkbox')).not.toBeChecked();
  await form.getByRole('textbox').fill('Resolvido');
  await form.getByRole('button', { name: 'Confirmar resolução' }).click();
  await expect(page.getByRole('listitem').filter({ hasText: 'Assunto s1' })).toHaveCount(0);
  await expect(page.getByRole('list', { name: 'Assuntos abertos' }).getByRole('listitem').filter({ hasText: 'Assunto s2' })).toBeVisible();
  expect(posts[0].body).toEqual({ status: 'resolved', resolution: 'Resolvido' });
  // link the message to the remaining subject
  await page.getByRole('button', { name: /Vincular a um assunto/ }).first().click();
  const dialog = page.getByRole('dialog', { name: 'Vincular a um assunto' });
  await dialog.getByRole('checkbox', { name: /OC-s2/ }).check();
  await dialog.getByRole('button', { name: 'Vincular', exact: true }).click();
  await expect(dialog).toHaveCount(0);
  expect(posts[1].body).toEqual({ message_id: 'm1', relation: 'evidence' });
});

test('assuntos desligados (403): a seção e o botão de vincular não aparecem', async ({ page }) => {
  await setup(page);
  await page.goto('/inbox');
  await page.getByRole('tab', { name: /Grupos/ }).click();
  await page.getByText('Grupo Sem Empresa').first().click();
  await expect(page.getByText('Aguardando resposta').first()).toBeVisible();
  await expect(page.getByText('Assuntos', { exact: true })).toHaveCount(0);
  await expect(page.getByRole('button', { name: /Vincular a um assunto/ })).toHaveCount(0);
});

test('chamados no ERP: prévia obrigatória antes de enviar, e o envio leva o token da prévia', async ({ page }) => {
  const posts: { url: string; body: any }[] = [];
  await setup(page, { subjects: [SUBJECT('s1')], posts, erp: true });
  await page.goto('/inbox');
  await page.getByRole('tab', { name: /Grupos/ }).click();
  await page.getByText('Grupo Sem Empresa').first().click();
  await expect(page.getByText('Chamados no ERP', { exact: true })).toBeVisible();
  await expect(page.getByText(/Ações indisponíveis \(2\)/)).toBeVisible();
  await page.getByRole('button', { name: 'Selecionar mensagens' }).click();
  await page.getByRole('checkbox', { name: /Selecionar mensagem/ }).first().check();
  await page.getByRole('button', { name: 'Enviar ao chamado', exact: true }).click();
  const dialog = page.getByRole('dialog', { name: 'Enviar ao chamado' });
  await dialog.getByRole('button', { name: 'Revisar envio' }).click();
  await expect(dialog.getByLabel('Texto que será enviado')).toContainText('Rafael');
  expect(posts.filter((x) => x.url.endsWith('/erp/followup'))).toHaveLength(0); // the preview alone sends nothing
  await dialog.getByRole('button', { name: 'Confirmar envio' }).click();
  await expect(dialog.getByLabel('Resultado do envio')).toContainText('enviado ao chamado');
  const sent = posts.find((x) => x.url.endsWith('/erp/followup'))!;
  expect(sent.body.confirmation_token).toBe('tok-e2e');
  expect(sent.body.service_case_id).toBe('s1');
});

test('copiloto: sugestão com evidência; aceitar rascunho de resposta só preenche o campo de mensagem', async ({ page }) => {
  const posts: { url: string; body: unknown }[] = [];
  const copilot = [{ id: 'sg1', conversation_id: GROUP, kind: 'reply_draft', status: 'proposed', text: 'Olá, já estamos verificando o seu link.', evidence_message_ids: ['m1'], confidence: 'medium', version: 1, created_at: NOW }];
  const { calls } = await setup(page, { copilot, posts });
  await page.goto('/inbox');
  await page.getByRole('tab', { name: /Grupos/ }).click();
  await page.getByText('Grupo Sem Empresa').first().click();
  await expect(page.getByText('Sugestões do Copiloto', { exact: true })).toBeVisible();
  await expect(page.getByText(/Nada foi feito ainda/)).toBeVisible();
  await expect(page.getByText('Sugestão de IA')).toBeVisible();
  await expect(page.getByText(/alguém pode me ajudar\?/).first()).toBeVisible(); // the evidence quotes the message
  await page.getByRole('button', { name: /Aceitar: Rascunho de resposta/ }).click();
  await expect(page.locator('textarea').last()).toHaveValue('Olá, já estamos verificando o seu link.');
  expect(posts.map((x) => x.url.split('/').slice(-2).join('/'))).toEqual(['sg1/accept']);
  expect(calls.filter((c) => c === `POST /inbox/conversations/${GROUP}/messages`)).toHaveLength(0); // never sent
});

test('comunidades na aba Grupos: filtro com totais do servidor, community_id na lista e marcador de pendência', async ({ page }) => {
  const listCalls: Record<string, string>[] = [];
  await setup(page, { communities: true, listCalls });
  await page.goto('/inbox');
  await page.getByRole('tab', { name: /Grupos/ }).click();
  const filter = page.getByRole('combobox', { name: 'Comunidade' });
  await expect(filter).toBeVisible();
  await expect(filter.getByRole('option')).toHaveText(['Todas (2)', 'Clientes Norte (1)', 'Sem comunidade (1)']);
  await expect(page.getByLabel('3 respostas pendentes')).toBeVisible();
  await filter.selectOption(COMMUNITY);
  await expect.poll(() => listCalls.at(-1)?.community_id).toBe(COMMUNITY);
  expect(listCalls.at(-1)?.view).toBe('group');
  await filter.selectOption('none');
  await expect.poll(() => listCalls.at(-1)?.community_id).toBe('none');
  await expect(page.getByRole('listitem').filter({ hasText: 'Grupo Norte' })).toHaveCount(0);
  await filter.selectOption('');
  await expect.poll(() => listCalls.at(-1)?.community_id).toBeUndefined();
});

test('comunidades 403: a aba Grupos continua plana, sem filtro', async ({ page }) => {
  const listCalls: Record<string, string>[] = [];
  await setup(page, { listCalls });
  await page.goto('/inbox');
  await page.getByRole('tab', { name: /Grupos/ }).click();
  await expect(page.getByText('Grupo Sem Empresa').first()).toBeVisible();
  await expect(page.getByRole('combobox', { name: 'Comunidade' })).toHaveCount(0);
  expect(listCalls.every((c) => c.community_id === undefined)).toBe(true);
});

test('Hub: conversa de grupo com lifecycle ligado não oferece Assumir/Finalizar/Transferir e mostra pendências', async ({ page }) => {
  const HUB = '99999999-0000-0000-0000-000000000001';
  const caps = { can_claim: false, can_transfer: false, can_finalize: false, session_lifecycle: false, can_triage: true, erp_enabled: true };
  const it = { id: 'aaaaaaaa-0000-0000-0000-000000000001', tenant_id: 'tenant-b', tenant_name: 'NorteNet', conversation_id: 'cccccccc-0000-0000-0000-000000000001', customer_name: 'Grupo Suporte Norte', channel: 'whatsapp', status: 'open', priority: 'normal', unread_count: 20, unread_capped: true, open_reply_obligations: 2, capabilities: caps, last_activity_at: NOW };
  await page.addInitScript((t) => {
    localStorage.setItem('token', 'mock-token');
    if (!localStorage.getItem('tenantId')) localStorage.setItem('tenantId', t);
    localStorage.setItem('sessionActive', 'true');
    localStorage.setItem('user', JSON.stringify({ id: 'u1', email: 'maria@k3g.example', name: 'Maria' }));
  }, TENANT);
  await page.route('**/api/v1/**', async (route) => {
    const url = new URL(route.request().url());
    const p = url.pathname.replace('/api/v1', '');
    const json = (body: unknown, status = 200) => route.fulfill({ status, contentType: 'application/json', body: JSON.stringify(body) });
    if (p.endsWith('/events') || p.includes('/presence')) return route.abort();
    if (p === '/hubs') return json({ items: [{ id: HUB, name: 'K3G Service Desk', role: 'hub_agent' }] });
    if (p === `/hubs/${HUB}/inbox`) return json({ items: [it], companies: [{ id: 'tenant-b', name: 'NorteNet', full_context: false }], has_more: false, count: 1, limit: 30, views_enabled: { 'tenant-b': true } });
    if (p === `/hubs/${HUB}/inbox/${it.id}`) {
      return json({ item: it, tenant: { id: 'tenant-b', name: 'NorteNet' }, access: { source: 'hub', can_reply: true, can_finalize: true }, conversation: { id: it.conversation_id, status: 'open', created_at: NOW, assignment: 'me', group: true }, messages: [{ id: 'm1', direction: 'inbound', message_type: 'text', body: 'Alguém aí?', status: 'received', created_at: NOW }] });
    }
    if (p === '/tenants') return json([{ id: TENANT, legal_name: 'K3G' }]);
    if (p.endsWith('/me/access')) return json({ permissions: [], role_key: 'tenant_agent' });
    return json({}, 404);
  });
  await page.goto('/inbox?instancia=tenant-b');
  const list = page.getByRole('list', { name: 'Conversas do Hub' });
  await expect(list.getByLabel('Mais de 20 mensagens não lidas')).toHaveText('20+');
  await expect(list.getByLabel('2 respostas pendentes')).toBeVisible();
  await list.getByText('Grupo Suporte Norte').click();
  await expect(page.getByText('Alguém aí?')).toBeVisible();
  await expect(page.getByRole('textbox')).toBeVisible();
  await expect(page.getByRole('button', { name: 'Assumir', exact: true })).toHaveCount(0);
  await expect(page.getByRole('button', { name: 'Finalizar atendimento' })).toHaveCount(0);
  await expect(page.getByRole('button', { name: 'Transferir conversa' })).toHaveCount(0);
});
