import { useQuery } from '@tanstack/react-query'
import { authAPI } from '../lib/api'
import { Button, Icon } from '../components/primitives'

// "Trocar senha". The password lives only in Keycloak (docs/product/AUDIT-AUTH-ONBOARDING-ADMIN.md, priority 4): there is no local form
// any more (it wrote users.password_hash, which sign-in never reads). The button goes through the same sign-in with Keycloak's
// UPDATE_PASSWORD action; Keycloak asks for the new password and then brings the person back signed in.
export const KEYCLOAK_PASSWORD_URL = '/api/v1/auth/oidc/start?action=password'
// Two-step verification (docs/ops/KEYCLOAK-2FA.md): Keycloak's CONFIGURE_TOTP, the same way. Required for administrators (Keycloak asks it
// at their sign-in by itself); optional for everybody else, who can register an authenticator here.
export const KEYCLOAK_TOTP_URL = '/api/v1/auth/oidc/start?action=totp'

export default function PasswordChangePage() {
  const mode = useQuery({ queryKey: ['auth-mode'], queryFn: () => authAPI.mode().then((r) => r.data), retry: false })
  const oidc = mode.data?.mode === 'oidc'

  return (
    <div className="min-h-screen bg-canvas flex items-center justify-center p-4">
      <div className="bg-surface border border-border-subtle rounded-card shadow-md max-w-md w-full p-8 text-center">
        <div className="inline-flex items-center justify-center w-12 h-12 bg-accent-primary-soft rounded-full mb-4">
          <Icon name="settings" className="w-6 h-6 text-accent-primary" />
        </div>
        <h1 className="text-2xl font-bold text-text-primary">Alterar senha</h1>
        {mode.isLoading && <p className="text-text-secondary mt-2">Carregando…</p>}
        {oidc && (
          <>
            <p className="text-text-secondary mt-2">
              A sua senha é a do login do OMNIRA. A troca é feita lá: você confirma quem é, escolhe a nova senha e volta para cá.
            </p>
            <Button className="mt-6 w-full" onClick={() => window.location.assign(KEYCLOAK_PASSWORD_URL)}>Trocar senha</Button>
            <p className="text-xs text-text-tertiary mt-4">Esqueceu a senha? Use “Esqueci minha senha” na tela de login.</p>
            <div className="border-t border-border-subtle mt-6 pt-6">
              <h2 className="text-lg font-semibold text-text-primary">Verificação em duas etapas</h2>
              <p className="text-text-secondary mt-2 text-sm">
                Além da senha, um código de 6 dígitos de um aplicativo autenticador (Google Authenticator, Microsoft Authenticator,
                FreeOTP). Obrigatória para administradores; opcional para os demais.
              </p>
              <Button variant="secondary" className="mt-4 w-full" onClick={() => window.location.assign(KEYCLOAK_TOTP_URL)}>
                Configurar verificação em duas etapas
              </Button>
            </div>
          </>
        )}
        {(mode.isError || (mode.data && !oidc)) && (
          <p className="text-text-secondary mt-2">
            Este servidor não usa o login do OMNIRA (provedor de identidade): não há senha para trocar neste ambiente.
          </p>
        )}
      </div>
    </div>
  )
}
