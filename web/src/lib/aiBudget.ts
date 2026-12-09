import axios from 'axios'
import { API_BASE } from './config'
import { authHeaders, getTenantId, handleUnauthorized, isUnauthorized } from './session'

// Mirrors internal/aiusage (simp/ai-cost): limits and usage of the PLATFORM AI (copilot, summaries, flows, groups). Every cost is
// an internal ESTIMATE from operator-typed prices, never the provider's invoice; null price = unknown cost.
export type AIBudgetPeriod = 'day' | 'month'

export interface AIBudgetLimit {
  tenant_id: string | null
  set_by: 'operator' | 'tenant'
  period: AIBudgetPeriod
  max_tokens: number | null
  max_cost_usd: number | null
  updated_at: string
}

export interface AIBudgetUsage {
  period_start: string
  calls: number
  denied: number
  used_tokens: number
  estimated_cost_usd: number
  unpriced_calls: number
}

export interface TenantAIBudget {
  limits: AIBudgetLimit[]
  day: AIBudgetUsage
  month: AIBudgetUsage
}

export interface AIModelPrice {
  provider: string
  model: string
  input_usd_per_million_tokens: number
  output_usd_per_million_tokens: number
  updated_at: string
}

export interface AIBilled {
  provider: string
  month: string
  amount_usd: number
  note: string
  recorded_at: string
}

export interface PlatformAIBudget {
  // OMNIRA_AI_REQUIRE_BUDGET (default on): the paid AI is blocked while the platform has no limit or a called model has no price.
  // blocked_reasons: 'budget_not_configured' | 'price_missing'; unpriced_models = models called in the last 30 days without a price.
  require_budget?: boolean
  blocked_reasons?: string[]
  unpriced_models?: { provider: string; model: string }[]
  limits: AIBudgetLimit[]
  day: AIBudgetUsage
  month: AIBudgetUsage
  tenants: { tenant_id: string; name: string; month: AIBudgetUsage; limits: AIBudgetLimit[] }[]
  prices: AIModelPrice[]
  billed: AIBilled[]
}

export interface LimitInput {
  period: AIBudgetPeriod
  max_tokens: number | null
  max_cost_usd: number | null
}

async function call<T>(fn: () => Promise<{ data: T }>): Promise<T> {
  try {
    return (await fn()).data
  } catch (err) {
    if (isUnauthorized(err)) handleUnauthorized()
    throw err
  }
}

const tenantBase = () => `${API_BASE}/tenants/${getTenantId()}/integrations/ai/budget`
const platformBase = `${API_BASE}/platform/ai-budget`

export const tenantAIBudgetAPI = {
  get: () => call<{ budget: TenantAIBudget; notice: string }>(() => axios.get(tenantBase(), { headers: authHeaders() })),
  setLimit: (body: LimitInput) =>
    call<{ budget: TenantAIBudget; notice: string }>(() => axios.put(`${tenantBase()}/limits`, body, { headers: authHeaders() })),
}

type PlatformResponse = { overview: PlatformAIBudget; notice: string }

export const platformAIBudgetAPI = {
  get: () => call<PlatformResponse>(() => axios.get(platformBase, { headers: authHeaders() })),
  setLimit: (body: LimitInput & { tenant_id: string | null }) =>
    call<PlatformResponse>(() => axios.put(`${platformBase}/limits`, body, { headers: authHeaders() })),
  setPrice: (body: { provider: string; model: string; input_usd_per_million_tokens: number; output_usd_per_million_tokens: number }) =>
    call<PlatformResponse>(() => axios.put(`${platformBase}/prices`, body, { headers: authHeaders() })),
  deletePrice: (provider: string, model: string) =>
    call<PlatformResponse>(() => axios.delete(`${platformBase}/prices`, { headers: authHeaders(), params: { provider, model } })),
  setBilled: (body: { provider: string; month: string; amount_usd: number; note: string }) =>
    call<PlatformResponse>(() => axios.put(`${platformBase}/billed`, body, { headers: authHeaders() })),
}

export const PERIOD_LABEL: Record<AIBudgetPeriod, string> = { day: 'Dia', month: 'Mês' }

export const fmtTokens = (n: number | null | undefined) => (n == null ? '—' : n.toLocaleString('pt-BR'))

export const fmtUSD = (n: number | null | undefined) =>
  n == null ? '—' : `US$ ${n.toLocaleString('pt-BR', { minimumFractionDigits: 2, maximumFractionDigits: 4 })}`

// The estimated cost, saying "desconhecido" whenever part of the usage had no configured price.
export function costLabel(u: AIBudgetUsage): string {
  if (u.calls === 0) return fmtUSD(0)
  if (u.estimated_cost_usd === 0 && u.unpriced_calls > 0) return 'desconhecido (sem preço cadastrado)'
  if (u.unpriced_calls > 0) return `${fmtUSD(u.estimated_cost_usd)} + desconhecido (${u.unpriced_calls} chamadas sem preço)`
  return fmtUSD(u.estimated_cost_usd)
}

// Parses an optional non-negative number typed by a person ("" = no limit). Returns undefined when invalid.
export function parseOptional(raw: string, integer: boolean): number | null | undefined {
  const t = raw.trim().replace(',', '.')
  if (t === '') return null
  if (integer ? !/^\d+$/.test(t) : !/^\d+(\.\d+)?$/.test(t)) return undefined
  return Number(t)
}

export function aiBudgetErrorMessage(err: unknown): string {
  const status = (err as { response?: { status?: number } })?.response?.status
  if (status === 403) return 'Somente administradores podem alterar o limite.'
  if (status === 422) return 'O limite está acima do teto definido pelo operador da plataforma.'
  if (status === 400) return 'Valor inválido.'
  return 'Não foi possível concluir. Tente novamente.'
}
