import { describe, it, expect } from 'vitest'
import { senderLabel, sameSpeaker, groupAuthorLabel } from '../lib/senderLabel'
import type { MessageItem } from '../types/api'

const msg = (over: Partial<MessageItem>): MessageItem => ({
  id: 'm', conversation_id: 'c', body: 'x', direction: 'outbound', status: 'sent', created_at: '2026-10-17T10:00:00Z', ...over,
})

describe('senderLabel', () => {
  it('names each kind of outbound sender, and the contact for inbound', () => {
    expect(senderLabel(msg({ sender_kind: 'agent' }))).toBe('Equipe')
    expect(senderLabel(msg({ sender_kind: 'automation' }))).toBe('Automação')
    expect(senderLabel(msg({ sender_kind: 'external_app' }))).toBe('Aplicativo externo')
    expect(senderLabel(msg({ sender_kind: 'device' }))).toBe('Celular da empresa')
    expect(senderLabel(msg({ direction: 'inbound' }), 'Maria')).toBe('Maria')
  })
  it('keeps the neutral name when an older server sends no kind', () => {
    expect(senderLabel(msg({}))).toBe('Equipe')
  })
  it('starts a new run when the kind changes on the same side', () => {
    expect(sameSpeaker(msg({ sender_kind: 'agent' }), msg({ sender_kind: 'agent' }))).toBe(true)
    expect(sameSpeaker(msg({ sender_kind: 'agent' }), msg({ sender_kind: 'automation' }))).toBe(false)
    expect(sameSpeaker(msg({ direction: 'inbound' }), msg({ direction: 'outbound' }))).toBe(false)
  })
})

describe('group conversation authors (ADR-0062)', () => {
  const base = { id: 'm', conversation_id: 'c', body: 'x', direction: 'inbound' as const, status: 'received' as const, created_at: '2026-12-08T00:00:00Z' }
  it('names each inbound message by its own author, phone when the name is unknown', () => {
    expect(senderLabel({ ...base, author_name: 'Rafael', author_phone: '+5592' }, undefined)).toBe('Rafael')
    expect(senderLabel({ ...base, author_phone: '+5592' }, undefined)).toBe('+5592')
  })
  it('starts a new run when the author changes inside a group', () => {
    expect(sameSpeaker({ ...base, author_participant_id: 'p1' }, { ...base, author_participant_id: 'p2' })).toBe(false)
    expect(sameSpeaker({ ...base, author_participant_id: 'p1' }, { ...base, author_participant_id: 'p1' })).toBe(true)
  })
  it('never names a group message after the conversation contact; falls back to the masked number, then "Participante"', () => {
    expect(senderLabel({ ...base, author_participant_id: 'p1' }, 'Contato da conversa', true)).toBe('Participante')
    expect(senderLabel({ ...base }, 'Contato da conversa', true)).toBe('Participante')
    expect(senderLabel({ ...base, author_participant_id: 'p1', author_phone: '+55 ••••• 4321' }, 'Contato', true)).toBe('+55 ••••• 4321')
    expect(senderLabel({ ...base, author_participant_id: 'p1', author_name: '  ' }, 'Contato', true)).toBe('Participante')
    expect(groupAuthorLabel({ author_name: 'Maria do Financeiro', author_phone: '+55 ••••• 4321' })).toBe('Maria do Financeiro')
    expect(groupAuthorLabel({})).toBe('Participante')
  })
})
