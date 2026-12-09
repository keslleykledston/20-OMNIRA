import { beforeEach, describe, expect, it, vi } from 'vitest'
import { screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import axios from 'axios'
import AIBudgetCard from '../components/settings/AIBudgetCard'
import PlatformAIBudgetPage from '../pages/PlatformAIBudgetPage'
import { renderAt, setSession } from './testUtils'
import type { AIBudgetUsage, TenantAIBudget } from '../lib/aiBudget'
import { costLabel } from '../lib/aiBudget'

vi.mock('axios')

const usage = (over: Partial<AIBudgetUsage> = {}): AIBudgetUsage => ({
  period_start: '2026-12-01', calls: 0, denied: 0, used_tokens: 0, estimated_cost_usd: 0, unpriced_calls: 0, ...over,
})
const NOTICE = 'Custos são estimativas internas da OMNIRA; não são o valor faturado.'

beforeEach(() => {
  vi.resetAllMocks()
  localStorage.clear()
  setSession()
})

describe('costLabel', () => {
  it('says unknown when part of the usage had no configured price, never a made-up value', () => {
    expect(costLabel(usage({ calls: 3, used_tokens: 900, unpriced_calls: 3 }))).toMatch(/desconhecido/)
    expect(costLabel(usage({ calls: 3, estimated_cost_usd: 0.5, unpriced_calls: 1 }))).toMatch(/\+ desconhecido/)
    expect(costLabel(usage({ calls: 2, estimated_cost_usd: 0.5 }))).not.toMatch(/desconhecido/)
  })
})

describe('AIBudgetCard (organization settings)', () => {
  it('shows usage, the ceiling, the estimate notice, and refuses a limit above the ceiling with a clear message', async () => {
    const budget: TenantAIBudget = {
      limits: [{ tenant_id: 't', set_by: 'operator', period: 'month', max_tokens: 1000, max_cost_usd: null, updated_at: '' }],
      day: usage({ calls: 2, used_tokens: 320, unpriced_calls: 2 }),
      month: usage({ calls: 2, used_tokens: 320, unpriced_calls: 2, denied: 1 }),
    }
    vi.mocked(axios.get).mockResolvedValue({ data: { budget, notice: NOTICE } })
    vi.mocked(axios.put).mockRejectedValue({ response: { status: 422 } })
    renderAt(<AIBudgetCard />)
    expect(await screen.findByTestId('ai-budget-notice')).toHaveTextContent('não são o valor faturado')
    expect(screen.getByText('1.000 tokens')).toBeInTheDocument()
    expect(screen.getAllByText(/desconhecido/).length).toBeGreaterThan(0)
    await userEvent.type(screen.getByLabelText('Máximo de tokens'), '5000')
    await userEvent.click(screen.getByRole('button', { name: 'Salvar limite' }))
    expect(await screen.findByText(/acima do teto/)).toBeInTheDocument()
    const [url, body] = vi.mocked(axios.put).mock.calls[0]
    expect(String(url)).toMatch(/\/integrations\/ai\/budget\/limits$/)
    expect(body).toEqual({ period: 'month', max_tokens: 5000, max_cost_usd: null })
  })
})

describe('PlatformAIBudgetPage (operator console)', () => {
  it('warns when there is no global limit and saves a price typed by the operator', async () => {
    const overview = { limits: [], day: usage(), month: usage(), tenants: [], prices: [], billed: [] }
    vi.mocked(axios.get).mockResolvedValue({ data: { overview, notice: NOTICE } })
    vi.mocked(axios.put).mockResolvedValue({ data: { overview, notice: NOTICE } })
    renderAt(<PlatformAIBudgetPage />)
    expect(await screen.findByRole('alert')).toHaveTextContent(/Nenhum limite global/)
    expect(screen.getByTestId('ai-budget-admission')).toHaveTextContent(/admissão por estimativa/)
    await userEvent.type(screen.getByLabelText('Modelo'), 'gemini-x')
    await userEvent.type(screen.getByLabelText('Entrada (US$/M)'), '0,5')
    await userEvent.type(screen.getByLabelText('Saída (US$/M)'), '2')
    await userEvent.click(screen.getByRole('button', { name: 'Salvar preço' }))
    await waitFor(() => expect(vi.mocked(axios.put)).toHaveBeenCalled())
    const [url, body] = vi.mocked(axios.put).mock.calls[0]
    expect(String(url)).toMatch(/\/platform\/ai-budget\/prices$/)
    expect(body).toEqual({ provider: 'gemini', model: 'gemini-x', input_usd_per_million_tokens: 0.5, output_usd_per_million_tokens: 2 })
  })

  it('explains why the paid AI is blocked (no global limit; a model without price) when OMNIRA_AI_REQUIRE_BUDGET is on', async () => {
    const overview = { require_budget: true, blocked_reasons: ['budget_not_configured', 'price_missing'], unpriced_models: [{ provider: 'gemini', model: 'gemini-x' }],
      limits: [], day: usage(), month: usage(), tenants: [], prices: [], billed: [] }
    vi.mocked(axios.get).mockResolvedValue({ data: { overview, notice: NOTICE } })
    renderAt(<PlatformAIBudgetPage />)
    const alerts = await screen.findAllByRole('alert')
    expect(alerts[0]).toHaveTextContent(/BLOQUEADA/)
    expect(screen.getByTestId('ai-budget-price-blocked')).toHaveTextContent('gemini/gemini-x')
  })
})
