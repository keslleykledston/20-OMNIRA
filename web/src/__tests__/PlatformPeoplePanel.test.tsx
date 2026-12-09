import { beforeEach, describe, expect, it, vi } from 'vitest';
import { screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import axios from 'axios';
import PlatformPeoplePanel from '../components/platform/PlatformPeoplePanel';
import { renderAt, setSession } from './testUtils';

vi.mock('axios');

describe('PlatformPeoplePanel (ADR-0038: take a person out of the whole platform)', () => {
  beforeEach(() => {
    vi.resetAllMocks();
    setSession();
  });

  it('deactivating asks first, sends only the e-mail and says what was ended', async () => {
    vi.mocked(axios.post).mockResolvedValue({ data: { user_id: 'u1', email: 'ana@x.test', status: 'inactive', sessions_revoked: 2, devices_revoked: 1, sign_in: 'disabled' } });
    renderAt(<PlatformPeoplePanel />);
    await userEvent.type(screen.getByLabelText(/E-mail da pessoa/), ' ana@x.test ');
    await userEvent.click(screen.getByRole('button', { name: 'Desligar da plataforma' }));
    const dialog = await screen.findByRole('dialog');
    expect(axios.post).not.toHaveBeenCalled();
    await userEvent.click(within(dialog).getByRole('button', { name: 'Desligar' }));
    await waitFor(() => expect(axios.post).toHaveBeenCalledTimes(1));
    const [url, body] = vi.mocked(axios.post).mock.calls[0] as [string, unknown];
    expect(url).toMatch(/\/platform\/people\/deactivate$/);
    expect(body).toEqual({ email: 'ana@x.test' });
    const result = await screen.findByRole('status');
    expect(result).toHaveTextContent('ana@x.test foi desligada da plataforma');
    expect(result).toHaveTextContent('2 sessões e 1 aplicativo encerrados');
    expect(result).toHaveTextContent('conta de login desligada no Keycloak');
  });

  it('a Keycloak failure is said plainly', async () => {
    vi.mocked(axios.post).mockResolvedValue({ data: { user_id: 'u1', email: 'ana@x.test', status: 'active', sessions_revoked: 0, devices_revoked: 0, sign_in: 'failed' } });
    renderAt(<PlatformPeoplePanel />);
    await userEvent.type(screen.getByLabelText(/E-mail da pessoa/), 'ana@x.test');
    await userEvent.click(screen.getByRole('button', { name: 'Reativar' }));
    await userEvent.click(within(await screen.findByRole('dialog')).getByRole('button', { name: 'Reativar' }));
    const result = await screen.findByRole('status');
    expect(result).toHaveTextContent('ana@x.test foi reativada');
    expect(result).toHaveTextContent('Keycloak não respondeu');
    expect(vi.mocked(axios.post).mock.calls[0][0]).toMatch(/\/platform\/people\/reactivate$/);
  });

  it('a refusal shows the server reason', async () => {
    vi.mocked(axios.post).mockRejectedValue({ response: { status: 422, data: 'you cannot deactivate yourself\n' } });
    renderAt(<PlatformPeoplePanel />);
    await userEvent.type(screen.getByLabelText(/E-mail da pessoa/), 'me@x.test');
    await userEvent.click(screen.getByRole('button', { name: 'Desligar da plataforma' }));
    await userEvent.click(within(await screen.findByRole('dialog')).getByRole('button', { name: 'Desligar' }));
    expect(await screen.findByRole('alert')).toHaveTextContent('you cannot deactivate yourself');
  });
});
