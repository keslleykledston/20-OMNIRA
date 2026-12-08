import type { MessageItem } from '../types/api'

/** Who spoke, as the timeline names it. `sender_kind` comes from the server and says only the kind, never an identity. */
export const SENDER_LABEL: Record<NonNullable<MessageItem['sender_kind']>, string> = {
  agent: 'Equipe',
  external_app: 'Aplicativo externo',
  automation: 'Automação',
  device: 'Celular da empresa',
}

/**
 * The author of a WhatsApp group's message (ADR-0061): the name the server gives, else the (possibly masked) number, else "Participante".
 * Never the conversation's contact, the group, its company or the agent in charge: none of them wrote it.
 */
export function groupAuthorLabel(m: { author_name?: string; author_phone?: string }): string {
  return m.author_name?.trim() || m.author_phone?.trim() || 'Participante'
}

export function senderLabel(msg: MessageItem, contactName?: string, group = false): string | undefined {
  // in a group each inbound message has its own author (ADR-0061)
  if (msg.direction === 'inbound' && (group || msg.author_participant_id)) return groupAuthorLabel(msg)
  if (msg.direction === 'inbound') return msg.author_name || msg.author_phone || contactName
  // an older server sends no kind: keep the neutral name rather than guess
  return SENDER_LABEL[msg.sender_kind ?? 'agent'] ?? 'Equipe'
}

/** A new run starts when the side OR the kind of sender changes, so a bot line between two people is never merged into theirs. */
export function sameSpeaker(a: MessageItem, b: MessageItem): boolean {
  return a.direction === b.direction && (a.sender_kind ?? '') === (b.sender_kind ?? '') && (a.author_participant_id ?? '') === (b.author_participant_id ?? '')
}
