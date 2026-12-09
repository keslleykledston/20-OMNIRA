import { beforeEach, describe, expect, it, vi } from 'vitest'
import { screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import axios from 'axios'
import HttpDestinationsPage from '../pages/HttpDestinationsPage'
import { renderAt, setSession } from './testUtils'
import type { HTTPDestination } from '../lib/flows'

// Configurações > Integrações > Destinos HTTP dos fluxos (ADR-0019 adendo): só o administrador (integration.manage) cadastra; o segredo é
// só escrito, nunca lido; não existe campo de faixa privada (é do operador da plataforma).

vi.mock('axios')

const ERP: HTTPDestination = { id: 'd1', name: 'ERP', base_url: 'https://erp.example.com/api', auth_kind: 'bearer', auth_header: null, has_secret: true, active: true }

function server(opts: { permissions: string[]; items?: HTTPDestination[]; listStatus?: number }) {
  const items = opts.items ?? []
  vi.mocked(axios.get).mockImplementation(async (url: string) => {
    if (url.endsWith('/me/access')) return { data: { role_key: 'x', permissions: opts.permissions } }
    if (url.endsWith('/flow-http-destinations')) {
      if (opts.listStatus) return Promise.reject({ response: { status: opts.listStatus } })
      return { data: { items } }
    }
    return Promise.reject({ response: { status: 404 } })
  })
  vi.mocked(axios.post).mockImplementation(async (url: string, body?: unknown) => {
    if (url.endsWith('/flow-http-destinations')) return { data: { ...ERP, id: 'd9', ...(body as object), has_secret: !!(body as { secret?: string }).secret } }
    return Promise.reject({ response: { status: 404 } })
  })
  vi.mocked(axios.patch).mockImplementation(async (url: string, body?: unknown) => {
    if (url.endsWith('/flow-http-destinations/d1')) return { data: { ...ERP, ...(body as object) } }
    return Promise.reject({ response: { status: 404 } })
  })
}

describe('HttpDestinationsPage', () => {
  beforeEach(() => {
    vi.resetAllMocks()
    setSession()
  })

  it('lists destinations for a reader without offering to create or edit, and never shows a secret', async () => {
    server({ permissions: ['integration.read', 'flow.view'], items: [ERP] })
    renderAt(<HttpDestinationsPage />)
    expect(await screen.findByLabelText('Destino ERP')).toBeInTheDocument()
    expect(screen.getByText('https://erp.example.com/api')).toBeInTheDocument()
    expect(screen.getByText(/Token \(Bearer\) · credencial guardada/)).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: /Novo destino/ })).not.toBeInTheDocument()
    expect(screen.queryByRole('button', { name: 'Editar' })).not.toBeInTheDocument()
  })

  it('says it is not allowed for someone without integration.read nor flow.view', async () => {
    server({ permissions: [] })
    renderAt(<HttpDestinationsPage />)
    expect(await screen.findByText(/não tem permissão/)).toBeInTheDocument()
  })

  it('explains when the Flow Builder is off in this environment (404)', async () => {
    server({ permissions: ['integration.read', 'integration.manage'], listStatus: 404 })
    renderAt(<HttpDestinationsPage />)
    expect(await screen.findByText('Recurso não habilitado neste ambiente')).toBeInTheDocument()
  })

  it('the administrator creates a destination: write-only secret, no private-range field, clear purpose', async () => {
    server({ permissions: ['integration.read', 'integration.manage'] })
    const user = userEvent.setup()
    renderAt(<HttpDestinationsPage />)
    await user.click(await screen.findByRole('button', { name: /Novo destino/ }))
    expect(screen.getAllByText(/destino permitido para os fluxos/i).length).toBeGreaterThan(0)
    expect(screen.queryByLabelText(/faixa|cidr|rede privada/i)).toBeNull()
    await user.type(screen.getByLabelText('Nome'), 'ERP')
    await user.type(screen.getByLabelText('Endereço base'), 'https://erp.example.com/api')
    await user.selectOptions(screen.getByLabelText('Credencial'), 'header')
    await user.type(screen.getByLabelText('Nome do cabeçalho'), 'X-Api-Key')
    const secret = screen.getByLabelText('Segredo') as HTMLInputElement
    expect(secret.type).toBe('password')
    await user.type(secret, 'k-123')
    await user.click(screen.getByRole('button', { name: 'Salvar destino' }))
    await waitFor(() => expect(vi.mocked(axios.post)).toHaveBeenCalled())
    const [url, body] = vi.mocked(axios.post).mock.calls[0] as [string, Record<string, unknown>]
    expect(url).toMatch(/\/flow-http-destinations$/)
    expect(body).toEqual({ name: 'ERP', base_url: 'https://erp.example.com/api', auth_kind: 'header', auth_header: 'X-Api-Key', secret: 'k-123', active: true })
  })

  it('refuses locally an address that is not http(s) or carries credentials, before calling the server', async () => {
    server({ permissions: ['integration.read', 'integration.manage'] })
    const user = userEvent.setup()
    renderAt(<HttpDestinationsPage />)
    await user.click(await screen.findByRole('button', { name: /Novo destino/ }))
    await user.type(screen.getByLabelText('Nome'), 'X')
    await user.type(screen.getByLabelText('Endereço base'), 'ftp://user:pw@erp.example.com')
    expect(screen.getByRole('button', { name: 'Salvar destino' })).toBeDisabled()
    expect(vi.mocked(axios.post)).not.toHaveBeenCalled()
  })

  it('editing never pre-fills the secret; leaving it empty keeps it; deactivating is a toggle', async () => {
    server({ permissions: ['integration.read', 'integration.manage'], items: [ERP] })
    const user = userEvent.setup()
    renderAt(<HttpDestinationsPage />)
    await user.click(await screen.findByRole('button', { name: 'Editar' }))
    const secret = screen.getByLabelText('Segredo') as HTMLInputElement
    expect(secret.value).toBe('')
    expect(screen.getByText(/Deixe vazio para manter a credencial guardada/)).toBeInTheDocument()
    await user.click(screen.getByLabelText('Ativo (pode ser usado pelos fluxos)'))
    await user.click(screen.getByRole('button', { name: 'Salvar destino' }))
    await waitFor(() => expect(vi.mocked(axios.patch)).toHaveBeenCalled())
    const [url, body] = vi.mocked(axios.patch).mock.calls[0] as [string, Record<string, unknown>]
    expect(url).toMatch(/\/flow-http-destinations\/d1$/)
    expect(body).toEqual({ name: 'ERP', base_url: 'https://erp.example.com/api', auth_kind: 'bearer', auth_header: null, active: false })
    expect(body).not.toHaveProperty('secret')
  })

  it('warns that changing the host of a destination with a credential needs the secret again', async () => {
    server({ permissions: ['integration.read', 'integration.manage'], items: [ERP] })
    const user = userEvent.setup()
    renderAt(<HttpDestinationsPage />)
    await user.click(await screen.findByRole('button', { name: 'Editar' }))
    const urlInput = screen.getByLabelText('Endereço base')
    await user.clear(urlInput)
    await user.type(urlInput, 'https://outro.example.com')
    expect(screen.getByText(/Mudou o servidor: digite a credencial de novo/)).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Salvar destino' })).toBeDisabled()
  })
})
