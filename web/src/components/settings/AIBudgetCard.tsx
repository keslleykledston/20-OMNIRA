import { useState } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { Button, Card, CardBody, CardHeader, Input } from '../primitives'
import {
  aiBudgetErrorMessage,
  costLabel,
  fmtTokens,
  fmtUSD,
  parseOptional,
  PERIOD_LABEL,
  tenantAIBudgetAPI,
  type AIBudgetLimit,
  type AIBudgetPeriod,
  type AIBudgetUsage,
} from '../../lib/aiBudget'
import { getTenantId } from '../../lib/session'

function limitText(l?: AIBudgetLimit): string {
  if (!l) return 'sem limite'
  const parts = []
  if (l.max_tokens != null) parts.push(`${fmtTokens(l.max_tokens)} tokens`)
  if (l.max_cost_usd != null) parts.push(fmtUSD(l.max_cost_usd))
  return parts.join(' / ')
}

function UsageRow({ period, usage, ceiling, own }: { period: AIBudgetPeriod; usage: AIBudgetUsage; ceiling?: AIBudgetLimit; own?: AIBudgetLimit }) {
  return (
    <tr className="border-t border-border-subtle">
      <td className="py-2 pr-3 font-medium">{PERIOD_LABEL[period]}</td>
      <td className="py-2 pr-3">{fmtTokens(usage.used_tokens)}</td>
      <td className="py-2 pr-3">{costLabel(usage)}</td>
      <td className="py-2 pr-3">{usage.calls}</td>
      <td className="py-2 pr-3">{usage.denied}</td>
      <td className="py-2 pr-3">{limitText(ceiling)}</td>
      <td className="py-2">{limitText(own)}</td>
    </tr>
  )
}

// Platform AI consumption of this organization (simp/ai-cost) and its own limit, never above the operator's ceiling. Shown only to
// administrators; the API requires tenant.manage and RLS shows only this organization.
export default function AIBudgetCard() {
  const tenantId = getTenantId()
  const queryClient = useQueryClient()
  const key = ['ai-budget', tenantId]
  const { data, isLoading, isError } = useQuery({ queryKey: key, queryFn: tenantAIBudgetAPI.get })
  const [period, setPeriod] = useState<AIBudgetPeriod>('month')
  const [tokens, setTokens] = useState('')
  const [cost, setCost] = useState('')
  const [message, setMessage] = useState<{ kind: 'ok' | 'error'; text: string } | null>(null)

  const save = useMutation({
    mutationFn: tenantAIBudgetAPI.setLimit,
    onSuccess: (next) => {
      queryClient.setQueryData(key, next)
      setMessage({ kind: 'ok', text: 'Limite salvo.' })
    },
    onError: (err) => setMessage({ kind: 'error', text: aiBudgetErrorMessage(err) }),
  })

  const find = (setBy: 'operator' | 'tenant', p: AIBudgetPeriod) => data?.budget.limits.find((l) => l.set_by === setBy && l.period === p)

  const submit = (clear: boolean) => {
    setMessage(null)
    const t = clear ? null : parseOptional(tokens, true)
    const c = clear ? null : parseOptional(cost, false)
    if (t === undefined || c === undefined) {
      setMessage({ kind: 'error', text: 'Informe números sem sinal (tokens inteiros; dólares com ponto ou vírgula).' })
      return
    }
    save.mutate({ period, max_tokens: t, max_cost_usd: c })
  }

  return (
    <Card>
      <CardHeader>
        <h2 className="text-lg font-semibold text-text-primary">Consumo de IA da plataforma</h2>
        <p className="text-sm text-text-secondary">Copiloto, resumos, fluxos e grupos usam a IA da plataforma. Ao atingir um limite, essas funções param até o próximo período; o restante do atendimento continua.</p>
      </CardHeader>
      <CardBody>
        {isLoading ? (
          <p className="text-sm text-text-secondary">Carregando…</p>
        ) : isError || !data ? (
          <p className="text-sm text-status-danger">Não foi possível carregar o consumo de IA.</p>
        ) : (
          <>
            <div className="overflow-x-auto">
              <table className="w-full text-left text-sm">
                <thead className="text-text-secondary">
                  <tr>
                    <th className="pb-1 pr-3 font-medium">Período (UTC)</th>
                    <th className="pb-1 pr-3 font-medium">Tokens</th>
                    <th className="pb-1 pr-3 font-medium">Custo estimado</th>
                    <th className="pb-1 pr-3 font-medium">Chamadas</th>
                    <th className="pb-1 pr-3 font-medium">Bloqueadas</th>
                    <th className="pb-1 pr-3 font-medium">Teto do operador</th>
                    <th className="pb-1 font-medium">Limite da organização</th>
                  </tr>
                </thead>
                <tbody>
                  <UsageRow period="day" usage={data.budget.day} ceiling={find('operator', 'day')} own={find('tenant', 'day')} />
                  <UsageRow period="month" usage={data.budget.month} ceiling={find('operator', 'month')} own={find('tenant', 'month')} />
                </tbody>
              </table>
            </div>
            <p className="mt-3 text-xs text-text-secondary" data-testid="ai-budget-notice">
              {data.notice}
            </p>
            <div className="mt-4 grid gap-3 sm:grid-cols-4 sm:items-end">
              <label className="text-sm text-text-secondary">
                Período
                <select
                  className="mt-1 block w-full rounded-control border border-border-subtle bg-surface px-2 py-2 text-sm text-text-primary"
                  value={period}
                  onChange={(e) => setPeriod(e.target.value as AIBudgetPeriod)}
                >
                  <option value="day">Dia</option>
                  <option value="month">Mês</option>
                </select>
              </label>
              <Input label="Máximo de tokens" inputMode="numeric" value={tokens} onChange={(e) => setTokens(e.target.value)} placeholder="sem limite" />
              <Input label="Máximo estimado (US$)" inputMode="decimal" value={cost} onChange={(e) => setCost(e.target.value)} placeholder="sem limite" />
              <div className="flex gap-2">
                <Button onClick={() => submit(false)} isLoading={save.isPending}>
                  Salvar limite
                </Button>
                <Button variant="secondary" onClick={() => submit(true)} disabled={save.isPending}>
                  Remover
                </Button>
              </div>
            </div>
            {message && (
              <p role="status" className={message.kind === 'ok' ? 'mt-2 text-sm text-status-success' : 'mt-2 text-sm text-status-danger'}>
                {message.text}
              </p>
            )}
          </>
        )}
      </CardBody>
    </Card>
  )
}
