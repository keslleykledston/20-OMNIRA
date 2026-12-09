import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { screen } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import PasswordChangePage from '../pages/PasswordChangePage';
import { authAPI } from '../lib/api';
import { renderAt } from './testUtils';

// Senha só no Keycloak (docs/product/AUDIT-AUTH-ONBOARDING-ADMIN.md, prioridade 4): a tela não tem mais formulário local (que gravava um
// hash que o login não lê); ela leva ao próprio Keycloak, com a ação UPDATE_PASSWORD.
vi.mock('../lib/api', () => ({ authAPI: { mode: vi.fn() } }));

describe('PasswordChangePage', () => {
  const assign = vi.fn();
  const original = window.location;
  beforeEach(() => {
    vi.clearAllMocks();
    Object.defineProperty(window, 'location', { configurable: true, value: { ...original, assign } });
  });
  afterEach(() => {
    Object.defineProperty(window, 'location', { configurable: true, value: original });
  });

  it('with the identity provider, has no password field and sends the person to Keycloak to change it', async () => {
    vi.mocked(authAPI.mode).mockResolvedValue({ data: { mode: 'oidc' } } as never);
    const { container } = renderAt(<PasswordChangePage />);
    await userEvent.click(await screen.findByRole('button', { name: 'Trocar senha' }));
    expect(assign).toHaveBeenCalledWith('/api/v1/auth/oidc/start?action=password');
    expect(container.querySelector('input[type="password"]')).toBeNull();
  });

  it('offers the two-step verification setup at Keycloak (CONFIGURE_TOTP), optional for everybody', async () => {
    vi.mocked(authAPI.mode).mockResolvedValue({ data: { mode: 'oidc' } } as never);
    renderAt(<PasswordChangePage />);
    await userEvent.click(await screen.findByRole('button', { name: 'Configurar verificação em duas etapas' }));
    expect(assign).toHaveBeenCalledWith('/api/v1/auth/oidc/start?action=totp');
  });

  it('without the identity provider (development), says there is no password to change here', async () => {
    vi.mocked(authAPI.mode).mockResolvedValue({ data: { mode: 'dev', dev_auth: true } } as never);
    const { container } = renderAt(<PasswordChangePage />);
    expect(await screen.findByText(/não há senha para trocar neste ambiente/)).toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Trocar senha' })).toBeNull();
    expect(screen.queryByRole('button', { name: 'Configurar verificação em duas etapas' })).toBeNull();
    expect(container.querySelector('input[type="password"]')).toBeNull();
  });
});
