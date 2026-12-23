import { useState } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { Button, Card, CardBody, CardHeader, Input } from '../primitives'
import { getTenantId } from '../../lib/session'
import {
  RETENTION_CONFIRM_WORD,
  retentionAPI,
  type RetentionCount,
  type RetentionMediaSweep,
  type RetentionPolicy,
  type RetentionReport,
  type RetentionRun,
} from '../../lib/retention'

// Retention of data per organization (administrators only). It configures how long each kind of data is meant to be kept, SIMULATES what is past it
// (nothing is deleted), keeps legal holds, and — only when the server and the organization both allow it, and after a typed confirmation — erases the
// assistant's private memory. Operational history, media, summaries and audit are only reported.
const FIELDS: { key: keyof RetentionPolicy; label: string; unit: string; min: number; max: number }[] = [
  { key: 'messages_days', label: 'Mensagens originais', unit: 'dias', min: 30, max: 3650 },
  { key: 'media_days', label: 'Mídias originais', unit: 'dias', min: 7, max: 3650 },
  { key: 'copilot_private_days', label: 'Conversas privadas com o Copilot', unit: 'dias', min: 7, max: 3650 },
  { key: 'summaries_days', label: 'Resumos operacionais', unit: 'dias', min: 30, max: 3650 },
  { key: 'media_analysis_days', label: 'Transcrições e análises de mídia', unit: 'dias', min: 7, max: 3650 },
  { key: 'ai_cache_hours', label: 'Cache temporário de IA', unit: 'horas', min: 1, max: 720 },
  { key: 'audit_days', label: 'Auditoria', unit: 'dias', min: 90, max: 3650 },
]

const ROWS: { key: keyof RetentionReport; label: string }[] = [
  { key: 'messages', label: 'Mensagens originais' },
  { key: 'media_files', label: 'Mídias originais' },
  { key: 'media_analysis', label: 'Transcrições e análises' },
  { key: 'summaries', label: 'Resumos operacionais' },
  { key: 'audit', label: 'Auditoria' },
]

function ReportTable({ report }: { report: RetentionReport }) {
  const cp = report.copilot_private
  return (
    <div className="overflow-x-auto" data-testid="retention-report">
      {report.tenant_hold && <p className="mb-2 text-sm text-status-warning">Há uma retenção legal em toda a organização: nada é elegível.</p>}
      <table className="w-full text-left text-sm">
        <thead>
          <tr className="text-xs uppercase text-text-tertiary">
            <th className="py-1 pr-3">Categoria</th>
            <th className="py-1 pr-3">Passaram do prazo</th>
            <th className="py-1 pr-3">Elegíveis</th>
            <th className="py-1">Protegidos (retenção legal)</th>
          </tr>
        </thead>
        <tbody>
          {ROWS.map(({ key, label }) => {
            const c = report[key] as RetentionCount | undefined
            return (
              <tr key={key} className="border-t border-border-subtle">
                <td className="py-1 pr-3">{label} <span className="text-xs text-text-tertiary">(só relatório)</span></td>
                <td className="py-1 pr-3">{c?.past_retention ?? 0}</td>
                <td className="py-1 pr-3">{c?.eligible ?? 0}</td>
                <td className="py-1">{c?.held ?? 0}</td>
              </tr>
            )
          })}
          {cp && (
            <tr className="border-t border-border-subtle">
              <td className="py-1 pr-3">Conversas privadas com o Copilot <span className="text-xs text-text-tertiary">(apagável)</span></td>
              <td className="py-1 pr-3">{cp.eligible_sessions_aged + cp.eligible_sessions_access_revoked + cp.protected_by_pending_proposal + cp.held}</td>
              <td className="py-1 pr-3">
                {cp.eligible_sessions_aged + cp.eligible_sessions_access_revoked}
                {cp.eligible_sessions_access_revoked > 0 && <span className="text-xs text-text-tertiary"> ({cp.eligible_sessions_access_revoked} por acesso revogado)</span>}
              </td>
              <td className="py-1">
                {cp.held}
                {cp.protected_by_pending_proposal > 0 && <span className="text-xs text-text-tertiary"> + {cp.protected_by_pending_proposal} com ação pendente</span>}
              </td>
            </tr>
          )}
        </tbody>
      </table>
    </div>
  )
}

// The window the automatic media file sweep REALLY applies to this organization, and why (never promises a period the sweep does not follow).
function MediaSweepBlock({ sweep, saving, onToggle }: { sweep: RetentionMediaSweep; saving: boolean; onToggle: (explicit: boolean) => void }) {
  const own = sweep.source === 'policy'
  const why: Record<RetentionMediaSweep['why'], string> = {
    server_switch_off: `Este servidor ainda não aplica o prazo da política às mídias: vale o padrão de ${sweep.legacy_days} dias, mesmo que haja um prazo salvo.`,
    no_explicit_media_days: `Esta organização não definiu um prazo próprio de mídia: vale o padrão de ${sweep.legacy_days} dias.`,
    explicit_policy: 'A varredura segue o prazo definido por esta organização.',
  }
  return (
    <section aria-label="Prazo efetivo das mídias" data-testid="retention-media-sweep" className="rounded-md border border-border-subtle p-3 text-sm">
      <h3 className="mb-1 text-sm font-semibold text-text-primary">Arquivos de mídia: prazo efetivo</h3>
      <p className="text-text-primary">
        <strong>{sweep.effective_days} dias</strong>{' '}
        <span className="text-xs text-text-tertiary">({own ? 'prazo definido pela organização' : `padrão de ${sweep.legacy_days} dias`})</span>
      </p>
      <p className="mt-1 text-xs text-text-secondary">{why[sweep.why]}</p>
      {sweep.audio_days !== undefined && (
        <p className="mt-1 text-xs text-text-secondary">
          Áudios ficam <strong>{sweep.audio_days} dias</strong>, ou {sweep.audio_untranscribed_days} enquanto não houver transcrição.
        </p>
      )}
      <p className="mt-1 text-xs text-text-secondary">
        A varredura segue a política da organização neste servidor: <strong>{sweep.from_policy_enabled ? 'sim' : 'não'}</strong>.
      </p>
      <label className="mt-2 flex items-start gap-2 text-sm text-text-primary">
        <input type="checkbox" className="mt-1" checked={sweep.policy_explicit} disabled={saving} onChange={(e) => onToggle(e.target.checked)} />
        <span>
          Usar prazo próprio de mídia nesta organização ({sweep.policy_media_days} dias)
          <span className="block text-xs text-text-tertiary">Desmarcado, a organização herda o padrão. Salvar um valor em “Mídias originais” também marca esta opção.</span>
        </span>
      </label>
      <p className="mt-2 text-xs text-status-warning">
        Retenção legal sempre prevalece: arquivos cobertos por ela nunca são apagados pela varredura, qualquer que seja o prazo. O texto extraído (transcrições e análises) permanece.
      </p>
    </section>
  )
}

function runLine(r: RetentionRun) {
  const when = new Date(r.created_at).toLocaleString('pt-BR')
  const kind = r.kind === 'simulation' ? 'Simulação' : 'Expurgo'
  const status = r.status === 'completed' ? 'concluído' : r.status === 'refused' ? `recusado (${r.report.refused ?? ''})` : 'falhou'
  const cp = r.report.copilot_private
  const done = r.kind === 'execution' && cp && cp.sessions_erased !== undefined ? ` — ${cp.sessions_erased} conversas apagadas` : ''
  return `${when} · ${kind} ${status}${done}`
}

export default function RetentionCard() {
  const tenantId = getTenantId()
  const qc = useQueryClient()
  const view = useQuery({ queryKey: ['retention', tenantId], queryFn: retentionAPI.get, retry: false })
  const holds = useQuery({ queryKey: ['retention-holds', tenantId], queryFn: retentionAPI.holds, retry: false })
  const runs = useQuery({ queryKey: ['retention-runs', tenantId], queryFn: retentionAPI.runs, retry: false })
  const [draft, setDraft] = useState<Partial<Record<keyof RetentionPolicy, string>>>({})
  const [report, setReport] = useState<RetentionRun | null>(null)
  const [message, setMessage] = useState<{ kind: 'ok' | 'error'; text: string } | null>(null)
  const [confirm, setConfirm] = useState('')
  const [holdScope, setHoldScope] = useState<'tenant' | 'conversation'>('conversation')
  const [holdConv, setHoldConv] = useState('')
  const [holdReason, setHoldReason] = useState('')

  const refresh = () => {
    void qc.invalidateQueries({ queryKey: ['retention', tenantId] })
    void qc.invalidateQueries({ queryKey: ['retention-holds', tenantId] })
    void qc.invalidateQueries({ queryKey: ['retention-runs', tenantId] })
  }
  const fail = (e: unknown) => {
    const code = (e as { response?: { data?: { code?: string } } })?.response?.data?.code
    const text: Record<string, string> = {
      invalid: 'Valor fora do intervalo permitido.',
      server_switch_off: 'O expurgo está desligado neste servidor.',
      tenant_switch_off: 'Ative o expurgo desta organização antes.',
      not_confirmed: 'A confirmação digitada não confere.',
      hold_exists: 'Já existe uma retenção legal ativa para este escopo.',
      not_found: 'Conversa não encontrada nesta organização.',
      not_permitted: 'Sem permissão.',
    }
    setMessage({ kind: 'error', text: (code && text[code]) || 'Não foi possível concluir. Tente novamente.' })
    refresh()
  }

  const save = useMutation({
    mutationFn: (patch: Partial<RetentionPolicy>) => retentionAPI.update(patch),
    onSuccess: () => { setDraft({}); setMessage({ kind: 'ok', text: 'Política salva.' }); refresh() },
    onError: fail,
  })
  const simulate = useMutation({
    mutationFn: retentionAPI.simulate,
    onSuccess: (r) => { setReport(r); setMessage(null); refresh() },
    onError: fail,
  })
  const execute = useMutation({
    mutationFn: () => retentionAPI.execute(confirm),
    onSuccess: (r) => { setReport(r); setConfirm(''); setMessage({ kind: 'ok', text: 'Expurgo concluído.' }); refresh() },
    onError: fail,
  })
  const createHold = useMutation({
    mutationFn: () => retentionAPI.createHold({ scope: holdScope, conversation_id: holdScope === 'conversation' ? holdConv.trim() : undefined, reason: holdReason.trim() }),
    onSuccess: () => { setHoldReason(''); setHoldConv(''); setMessage({ kind: 'ok', text: 'Retenção legal criada.' }); refresh() },
    onError: fail,
  })
  const release = useMutation({ mutationFn: (id: string) => retentionAPI.releaseHold(id), onSuccess: refresh, onError: fail })

  // an older server without the retention routes: nothing to show (same as the other optional cards)
  if (view.isError && (view.error as { response?: { status?: number } } | null)?.response?.status === 404) return null
  const policy = view.data?.policy
  const value = (k: keyof RetentionPolicy) => draft[k] ?? String(policy?.[k] ?? '')
  const patch: Partial<RetentionPolicy> = {}
  let invalid = false
  for (const f of FIELDS) {
    if (draft[f.key] === undefined) continue
    const n = Number(draft[f.key])
    if (!Number.isInteger(n) || n < f.min || n > f.max) invalid = true
    else if (n !== policy?.[f.key]) (patch as Record<string, number>)[f.key] = n
  }
  const dirty = Object.keys(patch).length > 0
  const activeHolds = (holds.data?.holds ?? []).filter((h) => !h.released_at)
  const canErase = view.data?.server_erasure_enabled === true && policy?.enforcement_enabled === true
  const latestSim = report ?? (runs.data?.runs ?? []).find((r) => r.kind === 'simulation') ?? null

  return (
    <Card>
      <CardHeader>
        <h2 className="text-base font-semibold text-text-primary">Retenção de dados</h2>
      </CardHeader>
      <CardBody>
        <p className="mb-4 text-sm text-text-secondary">
          Define por quanto tempo cada tipo de dado deve ser mantido. A simulação apenas conta o que passou do prazo; nada é apagado automaticamente.
          Histórico, mídias, resumos e auditoria só são relatados. O expurgo, quando liberado, atinge apenas a memória privada do Copiloto.
        </p>
        <p className="mb-4 text-xs text-text-tertiary">{view.data?.notice}</p>
        {view.isLoading ? (
          <p className="text-sm text-text-tertiary">Carregando…</p>
        ) : view.isError || !policy ? (
          <p role="alert" className="text-sm text-status-danger">Não foi possível carregar a política. Recarregue a página.</p>
        ) : (
          <div className="flex flex-col gap-6">
            {view.data?.media_sweep && (
              <MediaSweepBlock sweep={view.data.media_sweep} saving={save.isPending} onToggle={(explicit) => save.mutate({ media_days_explicit: explicit })} />
            )}
            <form
              className="flex flex-col gap-4"
              onSubmit={(e) => {
                e.preventDefault()
                if (dirty && !invalid) save.mutate(patch)
              }}
            >
              <div className="grid grid-cols-1 gap-3 sm:grid-cols-2">
                {FIELDS.map((f) => (
                  <Input
                    key={f.key}
                    id={`retention-${f.key}`}
                    label={`${f.label} (${f.unit})`}
                    type="number"
                    inputMode="numeric"
                    min={f.min}
                    max={f.max}
                    value={value(f.key)}
                    onChange={(e) => { setDraft((d) => ({ ...d, [f.key]: e.target.value })); setMessage(null) }}
                    helperText={f.key === 'media_days' ? 'Ao salvar um valor aqui, ele passa a ser o prazo próprio da organização para os arquivos.' : f.key === 'ai_cache_hours' ? 'Reservado: ainda não há cache de IA armazenado.' : f.key === 'audit_days' ? 'Relatado; a auditoria não é apagada por este recurso.' : undefined}
                  />
                ))}
              </div>
              <label className="flex items-start gap-2 text-sm text-text-primary">
                <input
                  type="checkbox"
                  className="mt-1"
                  checked={policy.enforcement_enabled}
                  disabled={save.isPending}
                  onChange={(e) => save.mutate({ enforcement_enabled: e.target.checked })}
                />
                <span>
                  Permitir o expurgo da memória privada do Copiloto nesta organização
                  <span className="block text-xs text-text-tertiary">
                    Desligado por padrão. Mesmo ligado, o servidor precisa liberar o expurgo e cada execução exige confirmação digitada.
                    {view.data?.server_erasure_enabled ? '' : ' Neste servidor o expurgo está desligado.'}
                  </span>
                </span>
              </label>
              <div className="flex flex-wrap items-center gap-3">
                <Button type="submit" isLoading={save.isPending} disabled={!dirty || invalid || save.isPending}>Salvar</Button>
                <Button type="button" variant="tertiary" disabled={simulate.isPending} isLoading={simulate.isPending} onClick={() => simulate.mutate()}>
                  Simular expurgo
                </Button>
              </div>
              {invalid && <p role="alert" className="text-sm text-status-danger">Há valores fora do intervalo permitido.</p>}
            </form>

            {message && (
              <p role={message.kind === 'error' ? 'alert' : 'status'} className={`text-sm ${message.kind === 'error' ? 'text-status-danger' : 'text-status-success'}`}>{message.text}</p>
            )}

            {latestSim && (
              <section aria-label="Relatório de registros elegíveis">
                <h3 className="mb-2 text-sm font-semibold text-text-primary">
                  {latestSim.kind === 'simulation' ? 'Última simulação' : 'Último expurgo'} · {new Date(latestSim.created_at).toLocaleString('pt-BR')}
                </h3>
                {latestSim.kind === 'simulation' ? <ReportTable report={latestSim.report} /> : (
                  <p className="text-sm text-text-secondary">{runLine(latestSim)}</p>
                )}
              </section>
            )}

            <section aria-label="Retenção legal" className="flex flex-col gap-3">
              <h3 className="text-sm font-semibold text-text-primary">Retenção legal (preservação)</h3>
              <p className="text-xs text-text-tertiary">Enquanto houver retenção legal, o que ela cobre não é elegível nem apagado.</p>
              {activeHolds.length === 0 ? (
                <p className="text-sm text-text-tertiary">Nenhuma retenção legal ativa.</p>
              ) : (
                <ul className="flex flex-col gap-2">
                  {activeHolds.map((h) => (
                    <li key={h.id} className="flex flex-wrap items-center justify-between gap-2 rounded-md border border-border-subtle px-3 py-2 text-sm">
                      <span>
                        {h.scope === 'tenant' ? 'Toda a organização' : `Conversa ${h.conversation_id}`} — {h.reason}
                      </span>
                      <Button type="button" variant="tertiary" size="sm" disabled={release.isPending} onClick={() => release.mutate(h.id)}>Liberar</Button>
                    </li>
                  ))}
                </ul>
              )}
              <form
                className="grid grid-cols-1 gap-3 sm:grid-cols-3"
                onSubmit={(e) => {
                  e.preventDefault()
                  if (holdReason.trim().length >= 5 && (holdScope === 'tenant' || holdConv.trim())) createHold.mutate()
                }}
              >
                <label className="flex flex-col gap-1 text-sm text-text-primary">
                  Escopo
                  <select className="rounded-md border border-border-subtle bg-surface px-2 py-2" value={holdScope} onChange={(e) => setHoldScope(e.target.value as 'tenant' | 'conversation')}>
                    <option value="conversation">Uma conversa</option>
                    <option value="tenant">Toda a organização</option>
                  </select>
                </label>
                {holdScope === 'conversation' && (
                  <Input id="retention-hold-conv" label="ID da conversa" value={holdConv} onChange={(e) => setHoldConv(e.target.value)} />
                )}
                <Input id="retention-hold-reason" label="Motivo (mín. 5 caracteres)" value={holdReason} maxLength={500} onChange={(e) => setHoldReason(e.target.value)} />
                <div className="sm:col-span-3">
                  <Button type="submit" variant="secondary" isLoading={createHold.isPending} disabled={createHold.isPending || holdReason.trim().length < 5 || (holdScope === 'conversation' && !holdConv.trim())}>
                    Criar retenção legal
                  </Button>
                </div>
              </form>
            </section>

            <section aria-label="Expurgo da memória privada do Copiloto" className="flex flex-col gap-3">
              <h3 className="text-sm font-semibold text-text-primary">Expurgo da memória privada do Copiloto</h3>
              {canErase ? (
                <form
                  className="flex flex-col gap-3"
                  onSubmit={(e) => {
                    e.preventDefault()
                    if (confirm === RETENTION_CONFIRM_WORD) execute.mutate()
                  }}
                >
                  <p className="text-sm text-text-secondary">
                    Apaga as conversas privadas já vencidas (ou de quem perdeu o acesso), exceto as sob retenção legal ou com ação pendente. Não afeta histórico, mídias, auditoria nem o CRM.
                    Para confirmar, digite <code className="rounded bg-surface-subtle px-1">{RETENTION_CONFIRM_WORD}</code>.
                  </p>
                  <Input id="retention-confirm" label="Confirmação" value={confirm} onChange={(e) => setConfirm(e.target.value)} autoComplete="off" />
                  <div>
                    <Button type="submit" variant="danger" isLoading={execute.isPending} disabled={confirm !== RETENTION_CONFIRM_WORD || execute.isPending}>Apagar agora</Button>
                  </div>
                </form>
              ) : (
                <p className="text-sm text-text-tertiary">
                  Indisponível: {view.data?.server_erasure_enabled ? 'ative o expurgo desta organização acima.' : 'o expurgo está desligado neste servidor.'}
                </p>
              )}
            </section>

            {(runs.data?.runs ?? []).length > 0 && (
              <section aria-label="Histórico">
                <h3 className="mb-2 text-sm font-semibold text-text-primary">Histórico recente</h3>
                <ul className="flex flex-col gap-1 text-xs text-text-secondary">
                  {(runs.data?.runs ?? []).slice(0, 8).map((r) => <li key={r.id}>{runLine(r)}</li>)}
                </ul>
              </section>
            )}
          </div>
        )}
      </CardBody>
    </Card>
  )
}
