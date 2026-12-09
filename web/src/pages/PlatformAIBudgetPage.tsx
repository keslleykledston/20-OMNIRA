import { useState } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { Button, Card, CardBody, CardHeader, ErrorState, Input, LoadingState } from '../components/primitives'
import {
  costLabel,
  fmtTokens,
  fmtUSD,
  parseOptional,
  PERIOD_LABEL,
  platformAIBudgetAPI,
  type AIBudgetLimit,
  type AIBudgetPeriod,
} from '../lib/aiBudget'

const KEY = ['platform-ai-budget']

function limitText(ls: AIBudgetLimit[], setBy: 'operator' | 'tenant', p: AIBudgetPeriod): string {
  const l = ls.find((x) => x.set_by === setBy && x.period === p)
  if (!l) return 'sem limite'
  return [l.max_tokens != null ? `${fmtTokens(l.max_tokens)} tok` : '', l.max_cost_usd != null ? fmtUSD(l.max_cost_usd) : ''].filter(Boolean).join(' / ')
}

function errorText(err: unknown): string {
  const status = (err as { response?: { status?: number } })?.response?.status
  if (status === 400) return 'Valor inválido.'
  if (status === 404) return 'Somente operadores de plataforma.'
  return 'Não foi possível salvar. Tente novamente.'
}

// Admin console: the platform AI budget (simp/ai-cost). Platform and per-organization limits, prices per model (typed here, never
// invented by OMNIRA) and the amount the provider actually invoiced, to compare with the internal estimate.
export default function PlatformAIBudgetPage() {
  const queryClient = useQueryClient()
  const { data, isLoading, isError, refetch } = useQuery({ queryKey: KEY, queryFn: platformAIBudgetAPI.get })
  const [msg, setMsg] = useState<{ kind: 'ok' | 'error'; text: string } | null>(null)
  const done = (next: Awaited<ReturnType<typeof platformAIBudgetAPI.get>>) => {
    queryClient.setQueryData(KEY, next)
    setMsg({ kind: 'ok', text: 'Salvo.' })
  }
  const onError = (err: unknown) => setMsg({ kind: 'error', text: errorText(err) })
  const limit = useMutation({ mutationFn: platformAIBudgetAPI.setLimit, onSuccess: done, onError })
  const price = useMutation({ mutationFn: platformAIBudgetAPI.setPrice, onSuccess: done, onError })
  const delPrice = useMutation({ mutationFn: (p: { provider: string; model: string }) => platformAIBudgetAPI.deletePrice(p.provider, p.model), onSuccess: done, onError })
  const billed = useMutation({ mutationFn: platformAIBudgetAPI.setBilled, onSuccess: done, onError })

  // limit form (tenant '' = the whole platform)
  const [lTenant, setLTenant] = useState('')
  const [lPeriod, setLPeriod] = useState<AIBudgetPeriod>('month')
  const [lTokens, setLTokens] = useState('')
  const [lCost, setLCost] = useState('')
  // price form
  const [pProvider, setPProvider] = useState('gemini')
  const [pModel, setPModel] = useState('')
  const [pIn, setPIn] = useState('')
  const [pOut, setPOut] = useState('')
  // billed form
  const [bProvider, setBProvider] = useState('gemini')
  const [bMonth, setBMonth] = useState('')
  const [bAmount, setBAmount] = useState('')
  const [bNote, setBNote] = useState('')

  if (isLoading) return <LoadingState message="Carregando consumo de IA…" />
  if (isError || !data) {
    return (
      <div className="mx-auto max-w-xl p-6">
        <ErrorState title="Não foi possível carregar" message="Tente novamente." action={{ label: 'Tentar novamente', onClick: () => void refetch() }} />
      </div>
    )
  }
  const ov = data.overview

  const saveLimit = (clear: boolean) => {
    setMsg(null)
    const t = clear ? null : parseOptional(lTokens, true)
    const c = clear ? null : parseOptional(lCost, false)
    if (t === undefined || c === undefined) return setMsg({ kind: 'error', text: 'Números sem sinal (tokens inteiros).' })
    limit.mutate({ tenant_id: lTenant || null, period: lPeriod, max_tokens: t, max_cost_usd: c })
  }
  const savePrice = () => {
    setMsg(null)
    const i = parseOptional(pIn, false)
    const o = parseOptional(pOut, false)
    if (!pModel.trim() || i == null || o == null) return setMsg({ kind: 'error', text: 'Informe provedor, modelo e os dois preços (US$ por milhão de tokens).' })
    price.mutate({ provider: pProvider, model: pModel.trim(), input_usd_per_million_tokens: i, output_usd_per_million_tokens: o })
  }
  const saveBilled = () => {
    setMsg(null)
    const a = parseOptional(bAmount, false)
    if (!/^\d{4}-\d{2}$/.test(bMonth) || a == null) return setMsg({ kind: 'error', text: 'Informe o mês (AAAA-MM) e o valor faturado.' })
    billed.mutate({ provider: bProvider, month: bMonth, amount_usd: a, note: bNote })
  }
  const select = 'mt-1 block w-full rounded-control border border-border-subtle bg-surface px-2 py-2 text-sm text-text-primary'

  return (
    <div className="mx-auto max-w-5xl space-y-6 p-4 sm:p-6">
      <div>
        <h1 className="text-xl font-semibold text-text-primary">Consumo de IA da plataforma</h1>
        <p className="mt-1 text-sm text-text-secondary" data-testid="ai-budget-notice">
          {data.notice}
        </p>
        {ov.limits.length === 0 && (
          <p className="mt-2 text-sm text-status-danger" role="alert">
            {ov.require_budget
              ? 'Nenhum limite global configurado: a IA da plataforma está BLOQUEADA (OMNIRA_AI_REQUIRE_BUDGET). Defina um limite global em tokens ou US$ abaixo; o atendimento segue sem IA.'
              : 'Nenhum limite global configurado: o consumo da plataforma não tem teto.'}
          </p>
        )}
        {ov.require_budget && (ov.unpriced_models ?? []).length > 0 && (
          <p className="mt-2 text-sm text-status-danger" role="alert" data-testid="ai-budget-price-blocked">
            IA BLOQUEADA para o modelo sem preço cadastrado: {(ov.unpriced_models ?? []).map((m) => `${m.provider}/${m.model}`).join(', ')}.
            Cadastre o preço (US$ por milhão de tokens) na seção de preços abaixo.
          </p>
        )}
        {ov.require_budget && ov.limits.length > 0 && ov.prices.length === 0 && (ov.unpriced_models ?? []).length === 0 && (
          <p className="mt-2 text-sm text-text-secondary" data-testid="ai-budget-price-needed">
            Nenhum preço de modelo cadastrado: a IA só roda para modelos com preço cadastrado.
          </p>
        )}
      </div>

      <Card>
        <CardHeader>
          <h2 className="text-lg font-semibold text-text-primary">Plataforma (períodos em UTC)</h2>
        </CardHeader>
        <CardBody>
          <table className="w-full text-left text-sm">
            <thead className="text-text-secondary">
              <tr>
                <th className="pb-1 font-medium">Período</th>
                <th className="pb-1 font-medium">Tokens</th>
                <th className="pb-1 font-medium">Custo estimado</th>
                <th className="pb-1 font-medium">Chamadas</th>
                <th className="pb-1 font-medium">Bloqueadas</th>
                <th className="pb-1 font-medium">Limite</th>
              </tr>
            </thead>
            <tbody>
              {(['day', 'month'] as const).map((p) => (
                <tr key={p} className="border-t border-border-subtle">
                  <td className="py-2">{PERIOD_LABEL[p]}</td>
                  <td className="py-2">{fmtTokens(ov[p].used_tokens)}</td>
                  <td className="py-2">{costLabel(ov[p])}</td>
                  <td className="py-2">{ov[p].calls}</td>
                  <td className="py-2">{ov[p].denied}</td>
                  <td className="py-2">{limitText(ov.limits, 'operator', p)}</td>
                </tr>
              ))}
            </tbody>
          </table>
        </CardBody>
      </Card>

      <Card>
        <CardHeader>
          <h2 className="text-lg font-semibold text-text-primary">Organizações (mês corrente)</h2>
        </CardHeader>
        <CardBody>
          {ov.tenants.length === 0 ? (
            <p className="text-sm text-text-secondary">Nenhuma organização.</p>
          ) : (
            <div className="overflow-x-auto">
              <table className="w-full text-left text-sm">
                <thead className="text-text-secondary">
                  <tr>
                    <th className="pb-1 font-medium">Organização</th>
                    <th className="pb-1 font-medium">Tokens</th>
                    <th className="pb-1 font-medium">Custo estimado</th>
                    <th className="pb-1 font-medium">Bloqueadas</th>
                    <th className="pb-1 font-medium">Teto dia / mês</th>
                    <th className="pb-1 font-medium">Limite próprio dia / mês</th>
                  </tr>
                </thead>
                <tbody>
                  {ov.tenants.map((t) => (
                    <tr key={t.tenant_id} className="border-t border-border-subtle">
                      <td className="py-2">{t.name}</td>
                      <td className="py-2">{fmtTokens(t.month.used_tokens)}</td>
                      <td className="py-2">{costLabel(t.month)}</td>
                      <td className="py-2">{t.month.denied}</td>
                      <td className="py-2">
                        {limitText(t.limits, 'operator', 'day')} / {limitText(t.limits, 'operator', 'month')}
                      </td>
                      <td className="py-2">
                        {limitText(t.limits, 'tenant', 'day')} / {limitText(t.limits, 'tenant', 'month')}
                      </td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
          )}
        </CardBody>
      </Card>

      <Card>
        <CardHeader>
          <h2 className="text-lg font-semibold text-text-primary">Definir limite</h2>
          <p className="text-sm text-text-secondary" data-testid="ai-budget-admission">
            O limite é de admissão por estimativa: cada chamada só começa se o consumo + reservas + a estimativa dela (entrada estimada + saída máxima) couber. Chamadas
            admitidas juntas podem passar um pouco do limite no consumo real; nesse caso a próxima chamada é bloqueada até o período virar.
          </p>
          <p className="text-sm text-text-secondary">Sem organização = limite global. Com organização = teto dela (a organização só pode definir valores menores). Campos vazios + Remover apagam o limite.</p>
        </CardHeader>
        <CardBody>
          <div className="grid gap-3 sm:grid-cols-5 sm:items-end">
            <label className="text-sm text-text-secondary">
              Escopo
              <select className={select} value={lTenant} onChange={(e) => setLTenant(e.target.value)} aria-label="Escopo do limite">
                <option value="">Plataforma (global)</option>
                {ov.tenants.map((t) => (
                  <option key={t.tenant_id} value={t.tenant_id}>
                    {t.name}
                  </option>
                ))}
              </select>
            </label>
            <label className="text-sm text-text-secondary">
              Período
              <select className={select} value={lPeriod} onChange={(e) => setLPeriod(e.target.value as AIBudgetPeriod)}>
                <option value="day">Dia</option>
                <option value="month">Mês</option>
              </select>
            </label>
            <Input label="Máximo de tokens" inputMode="numeric" value={lTokens} onChange={(e) => setLTokens(e.target.value)} placeholder="sem limite" />
            <Input label="Máximo estimado (US$)" inputMode="decimal" value={lCost} onChange={(e) => setLCost(e.target.value)} placeholder="sem limite" />
            <div className="flex gap-2">
              <Button onClick={() => saveLimit(false)} isLoading={limit.isPending}>
                Salvar
              </Button>
              <Button variant="secondary" onClick={() => saveLimit(true)} disabled={limit.isPending}>
                Remover
              </Button>
            </div>
          </div>
        </CardBody>
      </Card>

      <Card>
        <CardHeader>
          <h2 className="text-lg font-semibold text-text-primary">Preços por modelo (US$ por milhão de tokens)</h2>
          <p className="text-sm text-text-secondary">A OMNIRA não traz preços: copie da página de preços do provedor. Sem preço, o custo é "desconhecido" e um limite em US$ bloqueia o modelo (não há como estimar); limites em tokens funcionam sempre.</p>
        </CardHeader>
        <CardBody>
          {ov.prices.length > 0 && (
            <table className="mb-4 w-full text-left text-sm">
              <thead className="text-text-secondary">
                <tr>
                  <th className="pb-1 font-medium">Provedor</th>
                  <th className="pb-1 font-medium">Modelo</th>
                  <th className="pb-1 font-medium">Entrada</th>
                  <th className="pb-1 font-medium">Saída</th>
                  <th />
                </tr>
              </thead>
              <tbody>
                {ov.prices.map((p) => (
                  <tr key={p.provider + p.model} className="border-t border-border-subtle">
                    <td className="py-2">{p.provider}</td>
                    <td className="py-2">{p.model}</td>
                    <td className="py-2">{fmtUSD(p.input_usd_per_million_tokens)}</td>
                    <td className="py-2">{fmtUSD(p.output_usd_per_million_tokens)}</td>
                    <td className="py-2 text-right">
                      <Button size="sm" variant="secondary" onClick={() => delPrice.mutate({ provider: p.provider, model: p.model })}>
                        Remover
                      </Button>
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          )}
          <div className="grid gap-3 sm:grid-cols-5 sm:items-end">
            <Input label="Provedor" value={pProvider} onChange={(e) => setPProvider(e.target.value)} />
            <Input label="Modelo" value={pModel} onChange={(e) => setPModel(e.target.value)} placeholder="ex.: o valor de OMNIRA_AI_MODEL" />
            <Input label="Entrada (US$/M)" inputMode="decimal" value={pIn} onChange={(e) => setPIn(e.target.value)} />
            <Input label="Saída (US$/M)" inputMode="decimal" value={pOut} onChange={(e) => setPOut(e.target.value)} />
            <Button onClick={savePrice} isLoading={price.isPending}>
              Salvar preço
            </Button>
          </div>
        </CardBody>
      </Card>

      <Card>
        <CardHeader>
          <h2 className="text-lg font-semibold text-text-primary">Valor faturado pelo provedor</h2>
          <p className="text-sm text-text-secondary">Registre o valor da fatura do mês para comparar com a estimativa interna. Não é cobrança.</p>
        </CardHeader>
        <CardBody>
          {ov.billed.length > 0 && (
            <ul className="mb-4 space-y-1 text-sm">
              {ov.billed.map((b) => (
                <li key={b.provider + b.month}>
                  {b.month} · {b.provider}: {fmtUSD(b.amount_usd)} {b.note && <span className="text-text-secondary">— {b.note}</span>}
                </li>
              ))}
            </ul>
          )}
          <div className="grid gap-3 sm:grid-cols-5 sm:items-end">
            <Input label="Provedor" value={bProvider} onChange={(e) => setBProvider(e.target.value)} />
            <Input label="Mês (AAAA-MM)" value={bMonth} onChange={(e) => setBMonth(e.target.value)} placeholder="2026-11" />
            <Input label="Valor (US$)" inputMode="decimal" value={bAmount} onChange={(e) => setBAmount(e.target.value)} />
            <Input label="Observação" value={bNote} onChange={(e) => setBNote(e.target.value)} />
            <Button onClick={saveBilled} isLoading={billed.isPending}>
              Registrar
            </Button>
          </div>
        </CardBody>
      </Card>

      {msg && (
        <p role="status" className={msg.kind === 'ok' ? 'text-sm text-status-success' : 'text-sm text-status-danger'}>
          {msg.text}
        </p>
      )}
    </div>
  )
}
