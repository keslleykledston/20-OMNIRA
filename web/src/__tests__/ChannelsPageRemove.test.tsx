import { beforeEach, describe, expect, it, vi } from 'vitest';
import { screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import axios from 'axios';
import ChannelsPage from '../pages/ChannelsPage';
import { renderAt, setSession } from './testUtils';

vi.mock('axios');
const unauthorized = vi.hoisted(() => vi.fn());
vi.mock('../lib/session', async (orig) => ({ ...(await orig<typeof import('../lib/session')>()), handleUnauthorized: unauthorized }));

const waha = {
  id: 'waha', name: 'WhatsApp (não oficial)', channel: 'whatsapp', kind: 'unofficial', connect_method: 'qr_session',
  capabilities: ['text'], enabled: true, inputs: [], displays: [],
};
const conn = { id: '11111111-aaaa-4bbb-8ccc-000000000001', provider: 'waha', provider_kind: 'unofficial', status: 'failed', capabilities: ['text'], created_at: '2026-12-20T06:56:05Z' };
let connections: object[] = [];

beforeEach(() => {
  vi.resetAllMocks();
  localStorage.clear();
  setSession();
  connections = [conn];
  vi.mocked(axios.get).mockImplementation(async (url: string) => {
    const u = String(url);
    if (u.endsWith('/channels/providers')) return { data: { items: [waha] } };
    if (u.endsWith('/channels/connections')) return { data: { items: connections } };
    if (u.endsWith(`/channels/connections/${conn.id}`)) return { data: conn };
    return Promise.reject({ response: { status: 404 } });
  });
});

// ADR-0063: the company removes a channel it no longer uses; the request is the DELETE of that connection and nothing else.
describe('ChannelsPage — remover canal', () => {
  it('asks for confirmation, then deletes that connection and takes it off the list', async () => {
    vi.mocked(axios.delete).mockImplementation(async () => {
      connections = [];
      return { data: undefined };
    });
    renderAt(<ChannelsPage />);
    await userEvent.click(await screen.findByRole('button', { name: /Ações de WhatsApp/ }));
    await userEvent.click(await screen.findByRole('menuitem', { name: 'Remover canal' }));
    expect(axios.delete).not.toHaveBeenCalled();

    const dialog = await screen.findByRole('dialog');
    expect(within(dialog).getByText(/continuam no histórico/)).toBeInTheDocument();
    await userEvent.click(within(dialog).getByRole('button', { name: 'Remover canal' }));

    await waitFor(() => expect(axios.delete).toHaveBeenCalledTimes(1));
    expect(String(vi.mocked(axios.delete).mock.calls[0][0])).toMatch(new RegExp(`/channels/connections/${conn.id}$`));
    await waitFor(() => expect(screen.queryByRole('button', { name: /Ações de WhatsApp/ })).toBeNull());
  });

  it('cancelling sends nothing', async () => {
    renderAt(<ChannelsPage />);
    await userEvent.click(await screen.findByRole('button', { name: /Ações de WhatsApp/ }));
    await userEvent.click(await screen.findByRole('menuitem', { name: 'Remover canal' }));
    const dialog = await screen.findByRole('dialog');
    await userEvent.click(within(dialog).getByRole('button', { name: /Cancelar/ }));
    expect(axios.delete).not.toHaveBeenCalled();
    expect(screen.getByRole('button', { name: /Ações de WhatsApp/ })).toBeInTheDocument();
  });

  it('a refusal leaves the channel listed and says so', async () => {
    vi.mocked(axios.delete).mockRejectedValue({ response: { status: 502 }, config: { method: 'delete' } });
    renderAt(<ChannelsPage />);
    await userEvent.click(await screen.findByRole('button', { name: /Ações de WhatsApp/ }));
    await userEvent.click(await screen.findByRole('menuitem', { name: 'Remover canal' }));
    await userEvent.click(within(await screen.findByRole('dialog')).getByRole('button', { name: 'Remover canal' }));
    expect(await screen.findByText(/gateway do WhatsApp não respondeu/)).toBeInTheDocument();
    expect(screen.getByRole('button', { name: /Ações de WhatsApp/ })).toBeInTheDocument();
  });
});
