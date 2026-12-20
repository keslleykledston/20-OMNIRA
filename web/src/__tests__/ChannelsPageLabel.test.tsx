import { beforeEach, describe, expect, it, vi } from 'vitest';
import { screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import axios from 'axios';
import ChannelsPage from '../pages/ChannelsPage';
import { renderAt, setSession } from './testUtils';

vi.mock('axios');
const unauthorized = vi.hoisted(() => vi.fn());
vi.mock('../lib/session', async (orig) => ({ ...(await orig<typeof import('../lib/session')>()), handleUnauthorized: unauthorized }));

const waha = { id: 'waha', name: 'WhatsApp (não oficial)', channel: 'whatsapp', kind: 'unofficial', connect_method: 'qr_session', capabilities: ['text'], enabled: true, inputs: [], displays: [] };
const crm = { id: 'k3g_crm', name: 'CRM K3G', channel: 'erp', kind: 'official', connect_method: 'credentials', capabilities: [], enabled: true, inputs: [], displays: [] };
const base = { provider: 'waha', provider_kind: 'unofficial', capabilities: ['text'], created_at: '2026-12-20T06:56:05Z' };
let connections: Record<string, unknown>[] = [];

beforeEach(() => {
  vi.resetAllMocks();
  localStorage.clear();
  setSession();
  vi.mocked(axios.get).mockImplementation(async (url: string) => {
    const u = String(url);
    if (u.endsWith('/channels/providers')) return { data: { items: [waha, crm] } };
    if (u.endsWith('/channels/connections')) return { data: { items: connections } };
    const one = connections.find((c) => u.endsWith(`/channels/connections/${c.id}`));
    if (one) return { data: one };
    return Promise.reject({ response: { status: 404 } });
  });
});

// ADR-0063, fatias 2 e 3: the company's own name for a channel, the reason a channel was stopped, and no "Número" on what is not a line.
describe('ChannelsPage — nome, aviso e número', () => {
  it('shows the label first with the provider beside it, and renames through PATCH', async () => {
    connections = [{ ...base, id: 'c-1', status: 'active', external_account_id: '559291110000', label: 'Suporte' }];
    vi.mocked(axios.patch).mockImplementation(async (_url, body) => {
      connections = [{ ...connections[0], label: (body as { label: string }).label }];
      return { data: connections[0] };
    });
    renderAt(<ChannelsPage />);
    expect(await screen.findByRole('heading', { name: 'Suporte' })).toBeInTheDocument();
    expect(screen.getByText(/WhatsApp \(não oficial\) · /)).toBeInTheDocument();
    expect(screen.getByText('+55 92 9111-0000')).toBeInTheDocument();

    await userEvent.click(screen.getByRole('button', { name: 'Ações de Suporte' }));
    await userEvent.click(await screen.findByRole('menuitem', { name: 'Renomear' }));
    const dialog = await screen.findByRole('dialog');
    const input = within(dialog).getByLabelText('Nome');
    expect(input).toHaveValue('Suporte');
    await userEvent.clear(input);
    await userEvent.type(input, 'Comercial');
    await userEvent.click(within(dialog).getByRole('button', { name: 'Salvar' }));

    await waitFor(() => expect(axios.patch).toHaveBeenCalledTimes(1));
    const [url, body] = vi.mocked(axios.patch).mock.calls[0];
    expect(String(url)).toMatch(/\/channels\/connections\/c-1$/);
    expect(body).toEqual({ label: 'Comercial' });
    expect(await screen.findByRole('heading', { name: 'Comercial' })).toBeInTheDocument();
  });

  it('says why a channel was stopped when another number was paired on it', async () => {
    connections = [{ ...base, id: 'c-2', status: 'disconnected', session_status: 'stopped', external_account_id: '559291110000', notice: 'number_mismatch' }];
    renderAt(<ChannelsPage />);
    const alert = await screen.findByRole('alert');
    expect(alert).toHaveTextContent(/Outro número foi pareado/);
    expect(alert).toHaveTextContent('+55 92 9111-0000');
  });

  it('a CRM connection shows its server, not a "Número", and cannot be renamed or removed here', async () => {
    connections = [{ id: 'c-3', provider: 'k3g_crm', provider_kind: 'official', status: 'active', capabilities: [], created_at: '2026-10-01T00:00:00Z', external_account_id: 'api.k3gsolutions.com.br' }];
    renderAt(<ChannelsPage />);
    expect(await screen.findByText('Servidor:')).toBeInTheDocument();
    expect(screen.queryByText('Número:')).toBeNull();
    await userEvent.click(screen.getByRole('button', { name: 'Ações de CRM K3G' }));
    expect(screen.queryByRole('menuitem', { name: 'Renomear' })).toBeNull();
    expect(screen.queryByRole('menuitem', { name: 'Remover canal' })).toBeNull();
  });
});
