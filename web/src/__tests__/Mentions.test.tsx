import { describe, expect, it, vi } from 'vitest'
import { render, screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import MessageComposer from '../components/inbox/MessageComposer'
import { filterMentions, mentionQuery, mentionsInText } from '../lib/mentions'

const PEOPLE = [
  { id: 'p-1', name: 'Felipe Redes' },
  { id: 'p-2', name: 'Ana' },
  { id: 'p-3', name: 'Beatriz (financeiro)' },
]

describe('mention helpers', () => {
  it('finds the "@term" under the cursor only at a word start', () => {
    expect(mentionQuery('@fe', 3)).toEqual({ query: 'fe', start: 0 })
    expect(mentionQuery('oi @', 4)).toEqual({ query: '', start: 3 })
    expect(mentionQuery('suporte@exemplo', 15)).toBeNull() // an e-mail is not a mention
    expect(mentionQuery('@fe e mais', 10)).toBeNull() // the cursor left the name
  })

  it('ranks name prefixes first and ignores accents and case', () => {
    expect(filterMentions(PEOPLE, 'FE').map((p) => p.id)).toEqual(['p-1'])
    expect(filterMentions(PEOPLE, 'an').map((p) => p.id)).toEqual(['p-2', 'p-3'])
    expect(filterMentions(PEOPLE, '').length).toBe(3)
  })

  it('keeps only the picked people whose name is still in the text', () => {
    expect(mentionsInText('oi @Ana', PEOPLE).map((p) => p.id)).toEqual(['p-2'])
    expect(mentionsInText('oi Ana', PEOPLE)).toEqual([])
  })
})

describe('"@" in the composer', () => {
  it('inserts the chosen name and hands who it is to the send', async () => {
    const onSend = vi.fn().mockResolvedValue(true)
    render(<MessageComposer draftKey="mention:a" onSend={onSend} mentionCandidates={PEOPLE} />)
    const box = screen.getByPlaceholderText('Escreva uma mensagem...') as HTMLTextAreaElement
    await userEvent.type(box, '@')
    expect(screen.getAllByRole('option')).toHaveLength(3)
    await userEvent.type(box, 'bea')
    expect(screen.getAllByRole('option')).toHaveLength(1)
    await userEvent.keyboard('{Enter}')
    expect(box.value).toBe('@Beatriz (financeiro) ')
    expect(onSend).not.toHaveBeenCalled()
    await userEvent.type(box, 'veja isto{Enter}')
    expect(onSend).toHaveBeenCalledWith('@Beatriz (financeiro) veja isto', undefined, [{ id: 'p-3', name: 'Beatriz (financeiro)' }])
  })

  it('sends no mention for a name the person erased, and Esc closes the list without choosing', async () => {
    const onSend = vi.fn().mockResolvedValue(true)
    render(<MessageComposer draftKey="mention:b" onSend={onSend} mentionCandidates={PEOPLE} />)
    const box = screen.getByPlaceholderText('Escreva uma mensagem...') as HTMLTextAreaElement
    await userEvent.type(box, '@an{Enter}')
    expect(box.value).toBe('@Ana ')
    await userEvent.clear(box)
    await userEvent.type(box, 'sem ninguém @')
    expect(screen.getAllByRole('option').length).toBeGreaterThan(0)
    await userEvent.keyboard('{Escape}')
    expect(screen.queryByRole('option')).not.toBeInTheDocument()
    await userEvent.keyboard('{Enter}')
    expect(onSend).toHaveBeenCalledWith('sem ninguém @', undefined)
  })

  it('without candidates the "@" is just a character', async () => {
    const onSend = vi.fn().mockResolvedValue(true)
    render(<MessageComposer draftKey="mention:c" onSend={onSend} />)
    await userEvent.type(screen.getByPlaceholderText('Escreva uma mensagem...'), '@fe{Enter}')
    expect(screen.queryByRole('option')).not.toBeInTheDocument()
    expect(onSend).toHaveBeenCalledWith('@fe', undefined)
  })
})
