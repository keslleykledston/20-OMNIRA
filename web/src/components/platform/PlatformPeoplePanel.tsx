import { useState } from 'react'
import { useMutation } from '@tanstack/react-query'
import { Button, Card, CardBody, CardHeader, ConfirmDialog, Input } from '../primitives'
import { platformPeopleAPI, type PlatformPersonStatus } from '../../lib/platformOperator'

// Take a person out of the whole platform, or back in (ADR-0038). Revoking a membership removes someone from ONE company (Equipe);
// this ends every session and app of theirs, turns off their Keycloak account and keeps their memberships for a reactivation.
const SIGN_IN: Record<PlatformPersonStatus['sign_in'], string> = {
  disabled: 'conta de login desligada no Keycloak.',
  enabled: 'conta de login religada no Keycloak.',
  unchanged: 'conta de login no Keycloak já estava assim (ou não existe).',
  failed: 'o Keycloak não respondeu: desligue/religue a conta lá manualmente.',
  not_configured: 'este servidor não gerencia contas no Keycloak: faça isso lá manualmente.',
}

function plural(n: number, one: string, many: string) {
  return `${n} ${n === 1 ? one : many}`
}

function describeError(err: unknown): string {
  const e = err as { response?: { status?: number; data?: unknown } }
  const body = typeof e?.response?.data === 'string' ? e.response.data.trim() : ''
  if (e?.response?.status === 422 && body) return body === 'no account with this e-mail' ? 'Nenhuma conta com este e-mail.' : body
  if (e?.response?.status === 404) return 'Só um operador de plataforma pode fazer isso.'
  return 'Não foi possível concluir a ação.'
}

export default function PlatformPeoplePanel() {
  const [email, setEmail] = useState('')
  const [confirm, setConfirm] = useState<null | boolean>(null) // the action waiting for confirmation: false = deactivate, true = reactivate
  const [result, setResult] = useState<PlatformPersonStatus | null>(null)
  const [error, setError] = useState<string | null>(null)
  const change = useMutation({
    mutationFn: (active: boolean) => platformPeopleAPI.setActive(email.trim(), active),
    onSuccess: (r) => { setResult(r); setError(null); setConfirm(null) },
    onError: (err) => { setError(describeError(err)); setResult(null); setConfirm(null) },
  })
  const valid = email.trim().includes('@')
  const ask = (active: boolean) => { setResult(null); setError(null); setConfirm(active) }

  return (
    <Card>
      <CardHeader>
        <h2 className="text-section-md font-semibold text-text-primary">Desligar pessoa da plataforma</h2>
      </CardHeader>
      <CardBody>
        <p className="text-body-sm text-text-secondary">
          Para tirar alguém de uma empresa só, use a Equipe dela. Aqui a pessoa sai do OMNIRA inteiro: todas as sessões e aplicativos são
          encerrados na hora e a conta de login é desligada no Keycloak. Os vínculos com as empresas ficam guardados para uma reativação.
        </p>
        <div className="mt-4 max-w-md">
          <Input label="E-mail da pessoa" type="email" value={email} onChange={(e) => setEmail(e.target.value)} maxLength={254} />
        </div>
        <div className="mt-3 flex gap-2">
          <Button size="sm" variant="danger" disabled={!valid || change.isPending} onClick={() => ask(false)}>Desligar da plataforma</Button>
          <Button size="sm" variant="secondary" disabled={!valid || change.isPending} onClick={() => ask(true)}>Reativar</Button>
        </div>
        {result && (
          <p role="status" className="mt-3 text-body-sm text-text-primary">
            {result.status === 'inactive'
              ? `${result.email} foi desligada da plataforma: ${plural(result.sessions_revoked, 'sessão', 'sessões')} e ${plural(result.devices_revoked, 'aplicativo', 'aplicativos')} encerrados; ${SIGN_IN[result.sign_in]}`
              : `${result.email} foi reativada: entra de novo com um login novo; ${SIGN_IN[result.sign_in]}`}
          </p>
        )}
        {error && <p role="alert" className="mt-3 text-body-sm text-status-danger">{error}</p>}
        <ConfirmDialog
          open={confirm !== null}
          title={confirm ? `Reativar ${email.trim()}?` : `Desligar ${email.trim()} da plataforma?`}
          message={confirm
            ? 'A pessoa volta a poder entrar, com os mesmos vínculos de antes. Sessões antigas continuam encerradas.'
            : 'Todas as sessões e aplicativos dessa pessoa são encerrados agora e a conta de login é desligada. Nada é apagado.'}
          confirmLabel={confirm ? 'Reativar' : 'Desligar'}
          destructive={!confirm}
          isPending={change.isPending}
          onConfirm={() => confirm !== null && change.mutate(confirm)}
          onCancel={() => setConfirm(null)}
        />
      </CardBody>
    </Card>
  )
}
