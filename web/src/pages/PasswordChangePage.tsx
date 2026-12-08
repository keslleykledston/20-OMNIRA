import { useQuery } from '@tanstack/react-query'
import { authAPI } from '../lib/api'
import { Button, Icon } from '../components/primitives'

// "Trocar senha". The password lives only in Keycloak (docs/product/AUDIT-AUTH-ONBOARDING-ADMIN.md, priority 4): there is no local form
// any more (it wrote users.password_hash, which sign-in never reads). The button goes through the same sign-in with Keycloak's
// UPDATE_PASSWORD action; Keycloak asks for the new password and then brings the person back signed in.
export const KEYCLOAK_PASSWORD_URL = '/api/v1/auth/oidc/start?action=password'

export default function PasswordChangePage() {
  const mode = useQuery({ queryKey: ['auth-mode'], queryFn: () => authAPI.mode().then((r) => r.data), retry: false })
  const oidc = mode.data?.mode === 'oidc'

  return (
    <div className="min-h-screen bg-gradient-to-br from-blue-50 to-indigo-100 flex items-center justify-center p-4">
      <div className="bg-white rounded-lg shadow-xl max-w-md w-full p-8 text-center">
        <div className="inline-flex items-center justify-center w-12 h-12 bg-indigo-100 rounded-full mb-4">
          <Icon name="settings" className="w-6 h-6 text-indigo-600" />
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
