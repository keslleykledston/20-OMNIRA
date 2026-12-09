import { beforeEach, describe, expect, it, vi } from 'vitest'
import { render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import axios from 'axios'
import MessageComposer from '../components/inbox/MessageComposer'
import QuickRepliesPage from '../pages/QuickRepliesPage'
import { applyVariables, filterQuickReplies, normalizeShortcut, slashQuery, type QuickReply } from '../lib/quickReplies'
import { renderAt, setSession } from './testUtils'

vi.mock('axios')

const qr = (shortcut: string, title: string, body: string, extra: Partial<QuickReply> = {}): QuickReply => ({
  id: `id-${shortcut}-${extra.queue_id ?? 'all'}`,
  shortcut,
  title,
  body,
  queue_id: null,
  active: true,
  updated_at: '2026-12-08T10:00:00Z',
  ...extra,
})

const REPLIES = [
  qr('ola', 'Saudação', 'Olá {nome_cliente}, aqui é {nome_agente}.'),
  qr('boleto', '2ª via do boleto', 'Segue o link da 2ª via.', { queue_id: 'q-fin', queue_name: 'Financeiro' }),
  qr('reinicie', 'Reiniciar roteador', 'Desligue o roteador por 30 segundos.'),
]

describe('quick reply helpers', () => {
  it('finds the "/term" under the cursor only at a word start', () => {
    expect(slashQuery('/bo', 3)).toEqual({ query: 'bo', start: 0 })
    expect(slashQuery('oi /bo', 6)).toEqual({ query: 'bo', start: 3 })
    expect(slashQuery('linha\n/', 7)).toEqual({ query: '', start: 6 })
    expect(slashQuery('http://x', 8)).toBeNull()
    expect(slashQuery('a/b', 3)).toBeNull()
    expect(slashQuery('/bo e mais', 10)).toBeNull() // the cursor left the shortcut
  })

  it('replaces only the variables it has a value for, never inventing one', () => {
    expect(applyVariables('Olá {nome_cliente}, sou {nome_agente}.', { nome_cliente: 'Maria', nome_agente: 'Ana' })).toBe('Olá Maria, sou Ana.')
    expect(applyVariables('Olá {nome_cliente}, sou {nome_agente}.', { nome_agente: ' ' })).toBe('Olá {nome_cliente}, sou {nome_agente}.')
    expect(applyVariables('{outra} fica', { nome_cliente: 'X' })).toBe('{outra} fica')
  })

  it('ranks shortcut prefixes first and ignores accents and case', () => {
    expect(filterQuickReplies(REPLIES, 'BO').map((r) => r.shortcut)).toEqual(['boleto'])
    expect(filterQuickReplies(REPLIES, 'saudacao').map((r) => r.shortcut)).toEqual(['ola'])
    expect(filterQuickReplies(REPLIES, 'o').map((r) => r.shortcut)).toEqual(['ola', 'boleto', 'reinicie'])
    expect(normalizeShortcut(' /Boas-Vindas ')).toBe('boas-vindas')
  })
})

describe('"/" in the composer', () => {
  const vars = { nome_cliente: 'Maria', nome_agente: 'Ana' }

  it('opens a filterable list, inserts the chosen body with the variables and never sends by itself', async () => {
    const onSend = vi.fn().mockResolvedValue(true)
    render(<MessageComposer draftKey="qr:a" onSend={onSend} quickReplies={REPLIES} quickReplyVars={vars} />)
    const box = screen.getByPlaceholderText('Escreva uma mensagem...') as HTMLTextAreaElement
    await userEvent.type(box, 'Oi! /')
    const list = screen.getByRole('listbox', { name: 'Respostas rápidas' })
    expect(within(list).getAllByRole('option')).toHaveLength(3)
    await userEvent.type(box, 're')
    expect(within(screen.getByRole('listbox')).getAllByRole('option').map((o) => o.textContent)).toEqual([expect.stringContaining('/reinicie')])
    await userEvent.clear(box)
    await userEvent.type(box, 'Oi! /')
    await userEvent.keyboard('{ArrowDown}')
    expect(screen.getAllByRole('option')[1]).toHaveAttribute('aria-selected', 'true')
    await userEvent.keyboard('{ArrowUp}{Enter}')
    expect(box.value).toBe('Oi! Olá Maria, aqui é Ana.')
    expect(onSend).not.toHaveBeenCalled()
    expect(screen.queryByRole('listbox')).toBeNull()
    await userEvent.keyboard('{Enter}')
    expect(onSend).toHaveBeenCalledWith('Oi! Olá Maria, aqui é Ana.', undefined)
  })

  it('keeps a variable it has no value for, so the agent completes it', async () => {
    render(<MessageComposer draftKey="qr:b" onSend={vi.fn()} quickReplies={REPLIES} quickReplyVars={{ nome_agente: 'Ana' }} />)
    const box = screen.getByPlaceholderText('Escreva uma mensagem...') as HTMLTextAreaElement
    await userEvent.type(box, '/ola')
    await userEvent.keyboard('{Tab}')
    expect(box.value).toBe('Olá {nome_cliente}, aqui é Ana.')
  })

  it('Esc closes the list and Enter then sends what was typed', async () => {
    const onSend = vi.fn().mockResolvedValue(true)
    render(<MessageComposer draftKey="qr:c" onSend={onSend} quickReplies={REPLIES} />)
    const box = screen.getByPlaceholderText('Escreva uma mensagem...')
    await userEvent.type(box, '/bol')
    expect(screen.getByRole('listbox')).toBeInTheDocument()
    await userEvent.keyboard('{Escape}')
    expect(screen.queryByRole('listbox')).toBeNull()
    await userEvent.keyboard('{Enter}')
    expect(onSend).toHaveBeenCalledWith('/bol', undefined)
  })

  it('a click on an option inserts it; with no match or no list the "/" is just a character', async () => {
    const onSend = vi.fn()
    const { unmount } = render(<MessageComposer draftKey="qr:d" onSend={onSend} quickReplies={REPLIES} />)
    const box = screen.getByPlaceholderText('Escreva uma mensagem...') as HTMLTextAreaElement
    await userEvent.type(box, '/xyz')
    expect(screen.queryByRole('listbox')).toBeNull()
    await userEvent.clear(box)
    await userEvent.type(box, '/rei')
    await userEvent.click(screen.getByRole('option', { name: /reinicie/ }))
    expect(box.value).toBe('Desligue o roteador por 30 segundos.')
    unmount()
    render(<MessageComposer draftKey="qr:e" onSend={onSend} />)
    await userEvent.type(screen.getByPlaceholderText('Escreva uma mensagem...'), '/ola')
    expect(screen.queryByRole('listbox')).toBeNull()
  })

  it('shows the queue a reply belongs to', async () => {
    render(<MessageComposer draftKey="qr:f" onSend={vi.fn()} quickReplies={REPLIES} />)
    await userEvent.type(screen.getByPlaceholderText('Escreva uma mensagem...'), '/bol')
    expect(screen.getByRole('option', { name: /boleto/ })).toHaveTextContent('Financeiro')
  })
})

function server(permissions: string[], items: QuickReply[] = REPLIES) {
  const writes: { method: string; url: string; body: unknown }[] = []
  vi.mocked(axios.get).mockImplementation(async (url: string, config?: { params?: unknown }) => {
    if (url.endsWith('/me/access')) return { data: { role_key: 'x', permissions } }
    if (url.endsWith('/quick-replies')) {
      expect(config?.params).toMatchObject({ include_inactive: true })
      return { data: { items } }
    }
    if (url.endsWith('/inbox/queue-options')) return { data: { items: [{ id: 'q-fin', name: 'Financeiro', mode: 'manual', is_default: false }] } }
    return Promise.reject({ response: { status: 404 } })
  })
  vi.mocked(axios.post).mockImplementation(async (url: string, body: unknown) => {
    writes.push({ method: 'POST', url, body })
    const b = body as { shortcut: string }
    if (b.shortcut === 'ola') return Promise.reject({ response: { status: 409 } })
    return { data: { ...qr(b.shortcut, 't', 'b'), ...(body as object) } }
  })
  vi.mocked(axios.patch).mockImplementation(async (url: string, body: unknown) => {
    writes.push({ method: 'PATCH', url, body })
    return { data: { ...REPLIES[0], ...(body as object) } }
  })
  return writes
}

beforeEach(() => {
  vi.resetAllMocks()
  setSession()
})

describe('Configurações > Respostas rápidas', () => {
  it('an administrator creates a queue reply; the shortcut is normalized and a duplicate is explained', async () => {
    const writes = server(['tenant.read', 'tenant.manage'])
    renderAt(<QuickRepliesPage />, '/settings/quick-replies')
    expect(await screen.findByText('/boleto')).toBeInTheDocument()
    expect(screen.getByText('Fila Financeiro')).toBeInTheDocument()
    await userEvent.click(screen.getByRole('button', { name: '+ Nova resposta' }))
    const dialog = await screen.findByRole('dialog')
    expect(within(dialog).getByRole('button', { name: 'Criar resposta' })).toBeDisabled()
    await userEvent.type(within(dialog).getByLabelText('Atalho'), '/Ola')
    await userEvent.type(within(dialog).getByLabelText('Título'), 'Outra saudação')
    await userEvent.type(within(dialog).getByLabelText('Texto'), 'Bom dia!')
    await userEvent.click(within(dialog).getByRole('button', { name: 'Criar resposta' }))
    expect(await within(dialog).findByRole('alert')).toHaveTextContent('Já existe uma resposta com este atalho')
    const shortcut = within(dialog).getByLabelText('Atalho')
    await userEvent.clear(shortcut)
    await userEvent.type(shortcut, 'Bom-Dia')
    await waitFor(() => expect(within(dialog).getByRole('option', { name: 'Somente na fila Financeiro' })).toBeInTheDocument())
    await userEvent.selectOptions(within(dialog).getByLabelText('Onde aparece'), 'q-fin')
    await userEvent.click(within(dialog).getByRole('button', { name: 'Criar resposta' }))
    await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
    expect(writes.at(-1)).toEqual({
      method: 'POST',
      url: expect.stringMatching(/\/tenants\/[^/]+\/quick-replies$/),
      body: { shortcut: 'bom-dia', title: 'Outra saudação', body: 'Bom dia!', queue_id: 'q-fin' },
    })
  })

  it('edits and deactivates (with confirmation); an inactive reply can be reactivated', async () => {
    const writes = server(['tenant.read', 'tenant.manage'], [REPLIES[0], { ...REPLIES[2], active: false }])
    renderAt(<QuickRepliesPage />, '/settings/quick-replies')
    const row = await screen.findByRole('listitem', { name: '/ola' })
    await userEvent.click(within(row).getByRole('button', { name: 'Editar' }))
    const dialog = await screen.findByRole('dialog')
    expect(within(dialog).getByLabelText('Texto')).toHaveValue('Olá {nome_cliente}, aqui é {nome_agente}.')
    await userEvent.clear(within(dialog).getByLabelText('Título'))
    await userEvent.type(within(dialog).getByLabelText('Título'), 'Saudação geral')
    await userEvent.click(within(dialog).getByRole('button', { name: 'Salvar' }))
    await waitFor(() => expect(writes).toHaveLength(1))
    expect(writes[0]).toMatchObject({ method: 'PATCH', url: expect.stringContaining('/quick-replies/id-ola-all'), body: { title: 'Saudação geral', queue_id: null } })

    await userEvent.click(within(screen.getByRole('listitem', { name: '/ola' })).getByRole('button', { name: 'Desativar' }))
    const confirm = await screen.findByRole('dialog')
    await userEvent.click(within(confirm).getByRole('button', { name: 'Desativar' }))
    await waitFor(() => expect(writes).toHaveLength(2))
    expect(writes[1]).toMatchObject({ method: 'PATCH', body: { active: false } })

    const inactive = screen.getByRole('listitem', { name: '/reinicie' })
    expect(within(inactive).getByText('inativa')).toBeInTheDocument()
    await userEvent.click(within(inactive).getByRole('button', { name: 'Reativar' }))
    await waitFor(() => expect(writes).toHaveLength(3))
    expect(writes[2]).toMatchObject({ method: 'PATCH', body: { active: true } })
  })

  it('whoever does not administer only reads', async () => {
    server(['tenant.read'])
    renderAt(<QuickRepliesPage />, '/settings/quick-replies')
    expect(await screen.findByText('/ola')).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: '+ Nova resposta' })).toBeNull()
    expect(screen.queryByRole('button', { name: 'Editar' })).toBeNull()
    expect(screen.getByText('Somente administradores podem alterar as respostas rápidas.')).toBeInTheDocument()
  })
})
