import { beforeEach, describe, expect, it, vi } from 'vitest';
import { cleanup, screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import axios from 'axios';
import HubAccessPage, { instanceLabel } from '../pages/HubAccessPage';
import ConversationsEntry from '../pages/ConversationsEntry';
import { renderAt, setSession } from './testUtils';
import type { AccessOverview } from '../lib/hub';

vi.mock('axios');
vi.mock('../pages/InboxWorkspace', () => ({ default: () => <div>Caixa completa da instância</div> }));
const unauthorized = vi.hoisted(() => vi.fn());
vi.mock('../lib/session', async (orig) => ({ ...(await orig<typeof import('../lib/session')>()), handleUnauthorized: unauthorized }));

const person = (id: string, email: string, name = '') => ({ user_id: id, email, name });
const overview = (): AccessOverview => ({
  hub_id: 'hub-1', hub_name: 'K3G Solutions',
  instances: [
    { tenant_id: 'A', name: 'Alfa', tenant_status: 'active', contract_status: 'active', admins: [person('u-adm', 'adm@alfa.com', 'Ana Admin')], direct_agents: 2, hub_agents: 1 },
    { tenant_id: 'B', name: 'Beta', tenant_status: 'suspended', contract_status: 'active', admins: [], direct_agents: 0, hub_agents: 0 },
    { tenant_id: 'C', name: 'Gama', tenant_status: 'active', contract_status: 'active', admins: [person('u1', 'um@gama.com'), person('u2', 'dois@gama.com')], direct_agents: 1, hub_agents: 0 },
  ],
  agents: [
    { ...person('u-hub', 'chefe@k3g.com', 'Chefe'), hub_role: 'hub_admin', grants: [], direct_instances: [], instances: 0 },
    { ...person('u-x', 'x@k3g.com', 'Xavier'), hub_role: 'hub_agent', grants: [{ tenant_id: 'A', mode: 'reply' }, { tenant_id: 'C', mode: 'read' }], direct_instances: [], instances: 2 },
    { ...person('u-y', 'y@k3g.com'), hub_role: 'hub_agent', grants: [{ tenant_id: 'A', mode: 'read' }], direct_instances: ['B'], instances: 2 },
  ],
});

let hubs: object[] = [];
let ov: AccessOverview;

function serve() {
  vi.mocked(axios.get).mockImplementation(async (url: string) => {
    if (String(url).endsWith('/hubs')) return { data: { items: hubs } };
    if (String(url).endsWith('/access')) return { data: ov };
    if (String(url).endsWith('/companies')) return { data: { items: ov.instances.map((i) => ({ id: i.tenant_id, legal_name: i.name, trade_name: i.name, display_name: i.name, status: i.tenant_status, contract_status: i.contract_status, capabilities: {}, channels: 0, integrations: 0, open_conversations: 0, agents: 0, created_at: new Date().toISOString() })), capabilities: [] } };
    return Promise.reject({ response: { status: 404 } });
  });
}

beforeEach(() => {
  vi.resetAllMocks();
  unauthorized.mockReset();
  localStorage.clear();
  setSession();
  hubs = [{ id: 'hub-1', name: 'K3G Solutions', role: 'hub_admin', can_manage_access: true, can_manage_companies: true }];
  ov = overview();
  serve();
});

describe('HubAccessPage', () => {
  it('is unavailable (and asks for nothing) for someone who is not an admin of a hub', async () => {
    hubs = [{ id: 'hub-1', name: 'K3G Solutions', role: 'hub_agent', can_manage_access: false }];
    renderAt(<HubAccessPage />);
    expect(await screen.findByText('Painel de acessos indisponível')).toBeInTheDocument();
    expect(vi.mocked(axios.get).mock.calls.some((c) => String(c[0]).includes('/access'))).toBe(false);
  });

  it('shows who works in one or in several instances, and what each cell allows', async () => {
    renderAt(<HubAccessPage />);
    const table = await screen.findByRole('table');
    expect(within(table).getByLabelText('Acesso de x@k3g.com em Alfa')).toHaveValue('reply');
    expect(within(table).getByLabelText('Acesso de x@k3g.com em Gama')).toHaveValue('read');
    expect(within(table).getByLabelText('Acesso de x@k3g.com em Beta')).toHaveValue('none');
    const rowX = within(table).getByText('Xavier').closest('tr')!;
    expect(within(rowX).getByText('2 instâncias')).toBeInTheDocument();
    // direct membership counts and is named: nobody hides a second instance
    const rowY = within(table).getByText('y@k3g.com', { selector: 'button' }).closest('tr')!; // the name opens the person's sheet
    expect(within(rowY).getByText(/Também é membro direto de: Beta/)).toBeInTheDocument();
    expect(within(table).getByText('Admin do Hub').closest('tr')).toBe(within(table).getByText('Chefe').closest('tr'));
    // a suspended instance cannot receive access
    expect(within(table).getByLabelText('Acesso de x@k3g.com em Beta')).toBeDisabled();
    expect(within(table).getByText('Suspensa')).toBeInTheDocument();
  });

  it('changing a cell sends exactly that agent, that instance and that mode', async () => {
    vi.mocked(axios.put).mockResolvedValue({ data: {} });
    renderAt(<HubAccessPage />);
    const sel = await screen.findByLabelText('Acesso de y@k3g.com em Gama');
    await userEvent.selectOptions(sel, 'reply');
    await waitFor(() => expect(axios.put).toHaveBeenCalledTimes(1));
    const [url, body] = vi.mocked(axios.put).mock.calls[0];
    expect(String(url)).toMatch(/\/hubs\/hub-1\/access\/agents\/u-y\/instances\/C$/);
    expect(body).toEqual({ mode: 'reply', valid_until: null });
  });

  it('the "Gerenciar" switch shows only where the contract delegates something and the person has access; it sends exactly that grant', async () => {
    ov = overview();
    ov.instances[0].management_scopes = ['channels']; // Alfa delegates; Gama delegates nothing
    ov.agents[1].grants[0].can_manage = false;
    serve();
    vi.mocked(axios.put).mockResolvedValue({ data: {} });
    renderAt(<HubAccessPage />);
    const box = await screen.findByLabelText('Gerenciar Alfa — x@k3g.com');
    expect(box).not.toBeChecked();
    expect(screen.queryByLabelText('Gerenciar Gama — x@k3g.com')).toBeNull(); // nothing delegated there
    expect(screen.queryByLabelText('Gerenciar Alfa — chefe@k3g.com')).toBeNull(); // no access in that cell, nothing to manage
    await userEvent.click(box);
    await waitFor(() => expect(axios.put).toHaveBeenCalledTimes(1));
    const [url, body] = vi.mocked(axios.put).mock.calls[0];
    expect(String(url)).toMatch(/\/hubs\/hub-1\/access\/agents\/u-x\/instances\/A\/management$/);
    expect(body).toEqual({ can_manage: true });
  });

  it('a server refusal is said in words and the table is reloaded', async () => {
    vi.mocked(axios.put).mockRejectedValue({ response: { status: 404 } });
    renderAt(<HubAccessPage />);
    await userEvent.selectOptions(await screen.findByLabelText('Acesso de y@k3g.com em Gama'), 'read');
    expect(await screen.findByRole('alert')).toHaveTextContent(/não administra este Hub/);
  });

  it('adding a person who already has an account sends the e-mail with the chosen access, and says it applied', async () => {
    vi.mocked(axios.post).mockResolvedValue({ data: { status: 'applied' } });
    renderAt(<HubAccessPage />);
    await userEvent.type(await screen.findByLabelText('Adicionar pessoa ao Hub'), 'novo@k3g.com');
    await userEvent.selectOptions(screen.getByLabelText('Acesso inicial em Alfa'), 'reply');
    await userEvent.selectOptions(screen.getByLabelText('Acesso inicial em Gama'), 'read');
    // a suspended instance is not offered
    expect(screen.queryByLabelText('Acesso inicial em Beta')).toBeNull();
    await userEvent.click(screen.getByRole('button', { name: 'Adicionar' }));
    await waitFor(() => expect(axios.post).toHaveBeenCalledTimes(1));
    expect(String(vi.mocked(axios.post).mock.calls[0][0])).toMatch(/\/hubs\/hub-1\/access\/invitations$/);
    expect(vi.mocked(axios.post).mock.calls[0][1]).toEqual({
      email: 'novo@k3g.com',
      access: [{ tenant_id: 'A', mode: 'reply' }, { tenant_id: 'C', mode: 'read' }],
    });
    expect(await screen.findByRole('alert')).toHaveTextContent(/já tinha conta.*com o acesso escolhido/);
  });

  it('adding a person with no access picked sends an empty list; a person without an account is told it waits for the first sign-in', async () => {
    vi.mocked(axios.post).mockResolvedValue({ data: { status: 'pending', expires_at: '2026-10-23T00:00:00Z' } });
    renderAt(<HubAccessPage />);
    await userEvent.type(await screen.findByLabelText('Adicionar pessoa ao Hub'), 'futuro@k3g.com');
    await userEvent.click(screen.getByRole('button', { name: 'Adicionar' }));
    await waitFor(() => expect(axios.post).toHaveBeenCalledTimes(1));
    expect(vi.mocked(axios.post).mock.calls[0][1]).toEqual({ email: 'futuro@k3g.com', access: [] });
    expect(await screen.findByRole('alert')).toHaveTextContent(/ainda não tem conta.*primeiro acesso/);
  });

  it('lists the authorizations that wait for a first sign-in and cancels one', async () => {
    ov = { ...overview(), invitations: [{ id: 'inv-1', email: 'futuro@k3g.com', access: [{ tenant_id: 'A', mode: 'reply' }], created_at: '2026-10-09T00:00:00Z', expires_at: '2026-10-23T00:00:00Z' }] };
    vi.mocked(axios.delete).mockResolvedValue({ data: {} });
    renderAt(<HubAccessPage />);
    const box = await screen.findByRole('region', { name: 'Autorizações aguardando o primeiro acesso' });
    expect(within(box).getByText('futuro@k3g.com')).toBeInTheDocument();
    expect(within(box).getByText(/Alfa: Ler e responder/)).toBeInTheDocument();
    await userEvent.click(within(box).getByRole('button', { name: 'Cancelar a autorização de futuro@k3g.com' }));
    await waitFor(() => expect(axios.delete).toHaveBeenCalledTimes(1));
    expect(String(vi.mocked(axios.delete).mock.calls[0][0])).toMatch(/\/hubs\/hub-1\/access\/invitations\/inv-1$/);
  });

  it('removing an agent asks first; cancelling changes nothing', async () => {
    renderAt(<HubAccessPage />);
    const rowX = (await screen.findByText('Xavier')).closest('tr')!;
    await userEvent.click(within(rowX).getByRole('button', { name: 'Remover do Hub' }));
    expect(await screen.findByText(/acessos deste agente às instâncias deste Hub terminam na hora/)).toBeInTheDocument();
    await userEvent.click(screen.getByRole('button', { name: 'Cancelar' }));
    expect(axios.delete).not.toHaveBeenCalled();
    // hub admins have no "remove" here: that is hubctl's
    const rowAdmin = screen.getByText('Chefe').closest('tr')!;
    expect(within(rowAdmin).queryByRole('button', { name: 'Remover do Hub' })).toBeNull();
  });

  it('one tab, one list: the instances tab shows each instance with its administrators when the person can manage instances', async () => {
    renderAt(<HubAccessPage />);
    await userEvent.click(await screen.findByRole('tab', { name: 'Instâncias' }));
    const alfa = await screen.findByRole('region', { name: 'Instância Alfa' });
    expect(within(alfa).getByText('Ana Admin')).toBeInTheDocument();
    expect(within(alfa).getByRole('button', { name: 'Suspender' })).toBeInTheDocument();
    expect(screen.getByRole('button', { name: 'Nova instância' })).toBeInTheDocument();
    // the old second screen is gone: no link to a separate "Empresas"/"Instâncias" page
    expect(screen.queryByRole('link', { name: /Empresas|Instâncias/ })).toBeNull();
  });

  it('the instances tab lists administrators, adds one and asks before withdrawing one', async () => {
    hubs = [{ id: 'hub-1', name: 'K3G Solutions', role: 'hub_admin', can_manage_access: true, can_manage_companies: false }];
    vi.mocked(axios.post).mockResolvedValue({ data: person('u-n', 'novo@alfa.com') });
    vi.mocked(axios.delete).mockResolvedValue({ data: {} });
    renderAt(<HubAccessPage />);
    await userEvent.click(await screen.findByRole('tab', { name: 'Instâncias' }));
    const alfa = await screen.findByRole('article', { name: 'Instância Alfa' });
    expect(within(alfa).getByText('Ana Admin')).toBeInTheDocument();
    expect(screen.getByRole('article', { name: 'Instância Beta' })).toHaveTextContent('Sem administrador');
    // a suspended instance takes no new administrator from here
    expect(within(screen.getByRole('article', { name: 'Instância Beta' })).queryByLabelText(/Novo administrador/)).toBeNull();

    await userEvent.type(within(alfa).getByLabelText('Novo administrador de Alfa'), 'novo@alfa.com');
    await userEvent.click(within(alfa).getByRole('button', { name: 'Adicionar' }));
    await waitFor(() => expect(axios.post).toHaveBeenCalledTimes(1));
    expect(String(vi.mocked(axios.post).mock.calls[0][0])).toMatch(/\/hubs\/hub-1\/access\/instances\/A\/admins$/);

    const gama = screen.getByRole('article', { name: 'Instância Gama' });
    await userEvent.click(within(gama).getByRole('button', { name: 'Retirar administração de dois@gama.com em Gama' }));
    expect(await screen.findByText(/continua na instância como atendente/)).toBeInTheDocument();
    await userEvent.click(screen.getByRole('button', { name: 'Retirar administração' }));
    await waitFor(() => expect(axios.delete).toHaveBeenCalledTimes(1));
    expect(String(vi.mocked(axios.delete).mock.calls[0][0])).toMatch(/\/hubs\/hub-1\/access\/instances\/C\/admins\/u2$/);
  });

  it('with two hubs administered, the admin picks which one the panel shows', async () => {
    hubs = [
      { id: 'hub-1', name: 'Primeiro', role: 'hub_admin', can_manage_access: true },
      { id: 'hub-2', name: 'Segundo', role: 'hub_admin', can_manage_access: true },
    ];
    renderAt(<HubAccessPage />);
    await screen.findByRole('table');
    await userEvent.selectOptions(screen.getByLabelText('Trocar de Hub'), 'hub-2');
    await waitFor(() => expect(vi.mocked(axios.get).mock.calls.some((c) => String(c[0]).endsWith('/hubs/hub-2/access'))).toBe(true));
  });

  it('says what each mode means, which queues each instance covers, and when the contract does not open the Workspace', async () => {
    ov.instances[0] = { ...ov.instances[0], queue_scope: { mode: 'listed', queue_ids: ['q1'], needs_review: false }, queues: [{ id: 'q1', name: 'Suporte' }], ceiling_missing: [] };
    ov.instances[2] = { ...ov.instances[2], queue_scope: { mode: 'legacy_all', queue_ids: [], needs_review: true }, ceiling_missing: ['conversation.read', 'media.read'] };
    renderAt(<HubAccessPage />);
    const legend = await screen.findByLabelText('O que cada acesso permite');
    expect(legend).toHaveTextContent(/Só leitura:.*anexos.*ficha do contato.*Não assume nem responde/);
    expect(legend).toHaveTextContent(/Ler e responder:.*assume, responde e transfere para um colega/);
    const table = await screen.findByRole('table');
    expect(within(table).getByText('Filas: Suporte')).toBeInTheDocument();
    expect(within(table).getByText(/contrato antigo: revisar/)).toBeInTheDocument();
    expect(within(table).getByText(/não libera o atendimento no Workspace/)).toBeInTheDocument();
  });

  it('a grant marked by migration 000226 says what it kept and what it did not get; keep or apply the mode', async () => {
    ov.agents[1] = { ...ov.agents[1], grants: [{ tenant_id: 'A', mode: 'reply', keys: ['conversation.read', 'conversation.claim', 'conversation.reply', 'conversation.transfer'], review_pending: true, review_withheld: ['contact.read', 'media.read'] }, { tenant_id: 'C', mode: 'read' }] };
    vi.mocked(axios.post).mockResolvedValue({ data: {} });
    vi.mocked(axios.put).mockResolvedValue({ data: {} });
    renderAt(<HubAccessPage />);
    const note = await screen.findByLabelText('Revisão pendente — x@k3g.com em Alfa');
    expect(note).toHaveTextContent(/ver as conversas, assumir conversas, responder, transferir para colega/);
    expect(note).toHaveTextContent(/Não liberado: ver a ficha do contato, abrir anexos recebidos/);
    expect(screen.queryByLabelText('Revisão pendente — x@k3g.com em Gama')).toBeNull();
    await userEvent.click(within(note).getByRole('button', { name: 'Manter como está' }));
    await waitFor(() => expect(axios.post).toHaveBeenCalled());
    expect(String(vi.mocked(axios.post).mock.calls[0][0])).toMatch(/\/hubs\/hub-1\/access\/agents\/u-x\/instances\/A\/review\/keep$/);
    await userEvent.click(within(note).getByRole('button', { name: 'Liberar o modo completo' }));
    await waitFor(() => expect(axios.put).toHaveBeenCalled());
    expect(String(vi.mocked(axios.put).mock.calls[0][0])).toMatch(/\/access\/agents\/u-x\/instances\/A$/);
    expect(vi.mocked(axios.put).mock.calls[0][1]).toMatchObject({ mode: 'reply' });
  });

  it('a marked grant says what happens to it when the legacy inbox goes away (on: warning; off: already the rule)', async () => {
    ov.agents[1] = { ...ov.agents[1], grants: [{ tenant_id: 'A', mode: 'reply', keys: ['conversation.read'], review_pending: true, review_withheld: ['media.read'] }] };
    renderAt(<HubAccessPage />);
    let note = await screen.findByLabelText('Revisão pendente — x@k3g.com em Alfa');
    expect(note).toHaveTextContent(/Se o inbox legado do Hub for desligado, esta pessoa atenderá só pelo que está liberado acima/);
    cleanup();
    hubs = [{ id: 'hub-1', name: 'K3G Solutions', role: 'hub_admin', can_manage_access: true, can_manage_companies: true, legacy_inbox_enabled: false }];
    renderAt(<HubAccessPage />);
    note = await screen.findByLabelText('Revisão pendente — x@k3g.com em Alfa');
    expect(note).toHaveTextContent(/O inbox legado do Hub está desligado: esta pessoa atende só pelo que está liberado acima/);
  });

  it('labels', () => {
    expect(instanceLabel(0)).toBe('Nenhuma instância');
    expect(instanceLabel(1)).toBe('Uma instância');
    expect(instanceLabel(3)).toBe('3 instâncias');
  });
});

describe('HubAccessPage: ficha da pessoa (ADR-0047)', () => {
  const pool = (id: string, name: string, tenants: { tenant_id: string; queue_id?: string }[], members: string[]) => ({
    id, name, description: '', distribution: 'manual',
    members: members.map((u) => ({ user_id: u, email: u + '@k3g.com', name: '', max_open: 7, load: 0 })),
    instances: tenants.map((t) => ({ ...t, name: t.tenant_id })),
  });
  let pools: any[] = [];
  beforeEach(() => {
    pools = [pool('p1', 'Suporte', [{ tenant_id: 'A' }, { tenant_id: 'C', queue_id: 'q9' }], ['u-y'])];
    const base = vi.mocked(axios.get).getMockImplementation()!;
    vi.mocked(axios.get).mockImplementation(async (url: string, ...rest: any[]) => {
      if (String(url).endsWith('/pools')) return { data: { items: pools } };
      return base(url, ...rest);
    });
    vi.mocked(axios.put).mockResolvedValue({ data: {} });
  });

  it('abre pelo nome e mostra cada instância com o acesso e as equipes que a atendem', async () => {
    const user = userEvent.setup();
    renderAt(<HubAccessPage />);
    await user.click(await screen.findByRole('button', { name: 'Xavier' }));
    const sheet = await screen.findByRole('dialog', { name: 'Ficha de Xavier' });
    expect(within(sheet).getByLabelText('Acesso de Xavier em Alfa')).toHaveValue('reply');
    expect(within(sheet).getByLabelText('Acesso de Xavier em Gama')).toHaveValue('read');
    expect(within(sheet).getByLabelText('Acesso de Xavier em Beta')).toBeDisabled();
    const alfa = within(sheet).getByRole('listitem', { name: 'Alfa — Xavier' });
    expect(await within(alfa).findByLabelText('Xavier na equipe Suporte')).not.toBeChecked();
    expect(within(alfa).getByText(/todas as filas desta instância · a equipe também atende Gama, e participar vale para todas/)).toBeInTheDocument();
    const gama = within(sheet).getByRole('listitem', { name: 'Gama — Xavier' });
    expect(within(gama).getByText(/Só com “Ler e responder”/)).toBeInTheDocument();
  });

  it('mudar o acesso numa instância manda exatamente aquela pessoa, aquela instância e aquele modo', async () => {
    const user = userEvent.setup();
    renderAt(<HubAccessPage />);
    await user.click(await screen.findByRole('button', { name: 'Xavier' }));
    const sheet = await screen.findByRole('dialog', { name: 'Ficha de Xavier' });
    await user.selectOptions(within(sheet).getByLabelText('Acesso de Xavier em Gama'), 'reply');
    await waitFor(() => expect(vi.mocked(axios.put)).toHaveBeenCalledWith(
      expect.stringMatching(/\/hubs\/hub-1\/access\/agents\/u-x\/instances\/C$/), expect.objectContaining({ mode: 'reply' }), expect.anything()));
  });

  it('entrar numa equipe relê a equipe e grava a lista com quem já estava, mais a pessoa', async () => {
    const user = userEvent.setup();
    renderAt(<HubAccessPage />);
    await user.click(await screen.findByRole('button', { name: 'Xavier' }));
    const sheet = await screen.findByRole('dialog', { name: 'Ficha de Xavier' });
    pools = [pool('p1', 'Suporte', [{ tenant_id: 'A' }], ['u-y', 'u-z'])]; // someone joined meanwhile
    await user.click(await within(sheet).findByLabelText('Xavier na equipe Suporte'));
    await waitFor(() => expect(vi.mocked(axios.put)).toHaveBeenCalledWith(
      expect.stringMatching(/\/hubs\/hub-1\/pools\/p1\/members$/),
      { members: [{ user_id: 'u-y', max_open: 7 }, { user_id: 'u-z', max_open: 7 }, { user_id: 'u-x', max_open: 10 }] },
      expect.anything()));
  });

  it('sair e voltar para a equipe na mesma ficha mantém a capacidade que a pessoa tinha', async () => {
    const user = userEvent.setup();
    pools = [pool('p1', 'Suporte', [{ tenant_id: 'A' }], ['u-x', 'u-y'])]; // max_open 7 each
    vi.mocked(axios.put).mockImplementation(async (url: string, body: any) => {
      const m = String(url).match(/\/pools\/([^/]+)\/members$/);
      if (m) pools = pools.map((p) => (p.id === m[1] ? { ...p, members: body.members.map((x: any) => ({ ...x, email: '', name: '', load: 0 })) } : p));
      return { data: {} };
    });
    renderAt(<HubAccessPage />);
    await user.click(await screen.findByRole('button', { name: 'Xavier' }));
    const sheet = await screen.findByRole('dialog', { name: 'Ficha de Xavier' });
    const box = await within(sheet).findByLabelText('Xavier na equipe Suporte');
    await waitFor(() => expect(box).toBeChecked());
    await user.click(box);
    await waitFor(() => expect(within(sheet).getByLabelText('Xavier na equipe Suporte')).not.toBeChecked());
    await user.click(within(sheet).getByLabelText('Xavier na equipe Suporte'));
    await waitFor(() => expect(within(sheet).getByLabelText('Xavier na equipe Suporte')).toBeChecked());
    const puts = vi.mocked(axios.put).mock.calls.filter((c) => String(c[0]).endsWith('/pools/p1/members'));
    expect(puts.at(-1)?.[1]).toEqual({ members: [{ user_id: 'u-y', max_open: 7 }, { user_id: 'u-x', max_open: 7 }] });
    expect(await within(sheet).findByText(/até 7 conversas ao mesmo tempo/)).toBeInTheDocument();
  });

  it('avisa quando a pessoa também é membro direta de uma instância', async () => {
    const user = userEvent.setup();
    renderAt(<HubAccessPage />);
    await user.click(await screen.findByRole('button', { name: 'y@k3g.com' }));
    const sheet = await screen.findByRole('dialog', { name: 'Ficha de y@k3g.com' });
    const beta = within(sheet).getByRole('listitem', { name: 'Beta — y@k3g.com' });
    expect(within(beta).getByText(/Também é membro direto desta instância/)).toBeInTheDocument();
    expect(within(beta).getByText(/Como membro direto, recebe pelas filas que o administrador da instância definir/)).toBeInTheDocument();
  });
});

describe('ConversationsEntry', () => {
  // the person's OWN instances (memberships); empty means a Hub-only person
  let mine: object[] = [{ id: 'T1', legal_name: 'Minha instância' }];
  beforeEach(() => { mine = [{ id: 'T1', legal_name: 'Minha instância' }]; });
  const tenants = (url: string) => (String(url).endsWith('/tenants') ? { data: mine } : null);
  const inbox = (companies: { id: string; name: string }[]) =>
    vi.mocked(axios.get).mockImplementation(async (url: string, cfg?: unknown) => {
      if (String(url).endsWith('/hubs')) return { data: { items: hubs } };
      if (tenants(url)) return tenants(url);
      if (String(url).includes('/inbox')) {
        const params = (cfg as { params?: Record<string, string> })?.params ?? {};
        return { data: { items: [], companies, has_more: false, count: 0, limit: Number(params.limit ?? 30) } };
      }
      return Promise.reject({ response: { status: 404 } });
    });

  it('keeps the classic workspace for someone with no Hub', async () => {
    hubs = [];
    inbox([]);
    renderAt(<ConversationsEntry />);
    expect(await screen.findByText('Caixa completa da instância')).toBeInTheDocument();
  });

  it('keeps the classic workspace when the Hub serves only the instance the person already has', async () => {
    mine = [{ id: 'A', legal_name: 'Alfa' }];
    inbox([{ id: 'A', name: 'Alfa' }]);
    localStorage.setItem('tenantId', 'A');
    renderAt(<ConversationsEntry />);
    expect(await screen.findByText('Caixa completa da instância')).toBeInTheDocument();
    expect(screen.queryByRole('tablist')).toBeNull();
  });

  it('one own instance plus one the Hub authorized: two tabs (own instance open), nothing is hidden', async () => {
    localStorage.setItem('tenantId', 'T1');
    inbox([{ id: 'A', name: 'Alfa' }]);
    renderAt(<ConversationsEntry />);
    expect(await screen.findByRole('tab', { name: 'Alfa' })).toBeInTheDocument();
    expect(screen.getByRole('tab', { name: 'Minha instância' })).toHaveAttribute('aria-selected', 'true');
    expect(await screen.findByText('Caixa completa da instância')).toBeInTheDocument();
  });

  it('a person with NO instance of their own and ONE authorized instance still gets the Hub text view of it (no empty classic workspace)', async () => {
    mine = [];
    inbox([{ id: 'A', name: 'Alfa' }]);
    renderAt(<ConversationsEntry />);
    expect(await screen.findByText(/Você acessa esta instância pelo Hub/)).toBeInTheDocument();
    expect(screen.queryByText('Caixa completa da instância')).toBeNull();
    // the list is narrowed to that instance (a screen filter: the server still decides what is readable)
    await waitFor(() => {
      const lists = vi.mocked(axios.get).mock.calls.filter((c) => String(c[0]).includes('/inbox') && (c[1] as { params: Record<string, unknown> }).params.limit === 30);
      expect(lists.length).toBeGreaterThan(0);
      expect(lists.every((c) => (c[1] as { params: Record<string, string> }).params.companies === 'A')).toBe(true);
    });
  });

  it('W5/W6: two or more instances never open an aggregated inbox nor a company filter', async () => {
    inbox([{ id: 'A', name: 'Alfa' }, { id: 'B', name: 'Beta' }]);
    renderAt(<ConversationsEntry />);
    expect(await screen.findByRole('tab', { name: 'Alfa' })).toBeInTheDocument();
    expect(screen.queryByRole('tab', { name: /^Todas/ })).toBeNull();
    expect(screen.queryByRole('button', { name: 'Filtrar por instância' })).toBeNull();
  });

  it('?modo=empresa asks for the classic workspace and never probes the Hub', async () => {
    inbox([{ id: 'A', name: 'Alfa' }, { id: 'B', name: 'Beta' }]);
    renderAt(<ConversationsEntry />, '/inbox?modo=empresa');
    expect(await screen.findByText('Caixa completa da instância')).toBeInTheDocument();
    expect(vi.mocked(axios.get).mock.calls.some((c) => String(c[0]).includes('/inbox'))).toBe(false);
  });

  it('falls back to the classic workspace when the Hub answers with an error', async () => {
    vi.mocked(axios.get).mockImplementation(async (url: string) => {
      if (String(url).endsWith('/hubs')) return { data: { items: hubs } };
      return Promise.reject({ response: { status: 500 } });
    });
    renderAt(<ConversationsEntry />);
    expect(await screen.findByText('Caixa completa da instância')).toBeInTheDocument();
  });
});
