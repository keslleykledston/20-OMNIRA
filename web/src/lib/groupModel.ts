import type { Group, GroupMessage, GroupMessageType, GroupPurpose, GroupSuggestionCategory } from './groups'

export const GROUP_PURPOSE_LABEL: Record<GroupPurpose, string> = {
  client_management: 'Cliente · Gestão',
  client_support: 'Cliente · Atendimento',
  client_indirect: 'Cliente indireto',
  internal_management: 'Interno · Gestão',
  internal_team: 'Interno · Equipe',
  partner: 'Parceiro',
  supplier: 'Fornecedor',
  other: 'Outros',
}

// Versão enxuta do rótulo, só para o selo ao lado do nome na lista de grupos (GroupList) — economiza espaço
// sem perder a distinção Cliente/Interno, que a cor sozinha não garante acessível.
export const GROUP_PURPOSE_SHORT_LABEL: Record<GroupPurpose, string> = {
  client_management: 'Cli · Gestão',
  client_support: 'Cli · Atend.',
  client_indirect: 'Cli · Indireto',
  internal_management: 'Int · Gestão',
  internal_team: 'Int · Equipe',
  partner: 'Parceiro',
  supplier: 'Fornecedor',
  other: 'Outros',
}

export const GROUP_PURPOSE_BADGE_VARIANT: Record<GroupPurpose, 'default' | 'success' | 'warning' | 'info'> = {
  client_management: 'info',
  client_support: 'success',
  client_indirect: 'info',
  internal_management: 'warning',
  internal_team: 'default',
  partner: 'info',
  supplier: 'warning',
  other: 'default',
}

export const GROUP_PURPOSE_OPTIONS: { value: GroupPurpose; label: string }[] = (
  ['client_management', 'client_support', 'client_indirect', 'internal_management', 'internal_team', 'partner', 'supplier', 'other'] as GroupPurpose[]
).map((value) => ({ value, label: GROUP_PURPOSE_LABEL[value] }))

// The five categories of the groups settings area. They are a coarser reading of the same purpose tag, never a
// second field: each category is one or more purposes, so the alert-channel rule, the Hub organizer and every
// other reader of purpose keep working with what is chosen here.
export type GroupCategory = 'direct_client' | 'indirect_client' | 'supplier' | 'internal' | 'other'

export const GROUP_CATEGORY_LABEL: Record<GroupCategory, string> = {
  direct_client: 'Cliente direto',
  indirect_client: 'Cliente indireto',
  supplier: 'Fornecedor',
  internal: 'Interno',
  other: 'Outros',
}

export const GROUP_CATEGORY_OPTIONS: { value: GroupCategory; label: string }[] = (
  ['direct_client', 'indirect_client', 'supplier', 'internal', 'other'] as GroupCategory[]
).map((value) => ({ value, label: GROUP_CATEGORY_LABEL[value] }))

const CATEGORY_OF: Record<GroupPurpose, GroupCategory> = {
  client_management: 'direct_client',
  client_support: 'direct_client',
  client_indirect: 'indirect_client',
  internal_management: 'internal',
  internal_team: 'internal',
  partner: 'other',
  supplier: 'supplier',
  other: 'other',
}

const DEFAULT_PURPOSE: Record<GroupCategory, GroupPurpose> = {
  direct_client: 'client_support',
  indirect_client: 'client_indirect',
  supplier: 'supplier',
  internal: 'internal_team',
  other: 'other',
}

export function groupCategory(purpose: GroupPurpose): GroupCategory {
  return CATEGORY_OF[purpose] ?? 'other'
}

/** The purpose to save for a category: the group's own one when it already is of that category (a finer choice
 * made elsewhere, ex.: Cliente · Gestão, is not undone), else the category's default. */
export function purposeForCategory(category: GroupCategory, current: GroupPurpose): GroupPurpose {
  return groupCategory(current) === category ? current : DEFAULT_PURPOSE[category]
}

/** A group nobody sorted yet: still at the default tag and still waiting for the decision to read it. */
export function isUncategorized(g: Pick<Group, 'purpose' | 'reading_state'>): boolean {
  return g.purpose === 'other' && g.reading_state === 'pending'
}

// Suggestion left by the AI observer (ADR-0055) — a hint for a human to review, never acted on.
export const GROUP_SUGGESTION_LABEL: Record<GroupSuggestionCategory, string> = {
  request: 'Pedido',
  complaint: 'Reclamação',
  question: 'Dúvida',
  info: 'Informativo',
  other: 'Outro',
}

export const GROUP_SUGGESTION_BADGE_VARIANT: Record<GroupSuggestionCategory, 'default' | 'success' | 'warning' | 'info'> = {
  request: 'info',
  complaint: 'warning',
  question: 'info',
  info: 'default',
  other: 'default',
}

const TYPE_LABEL: Record<GroupMessageType, string> = {
  text: '',
  image: 'Foto',
  video: 'Vídeo',
  audio: 'Áudio',
  document: 'Documento',
  sticker: 'Figurinha',
  location: 'Localização',
  other: 'Mídia',
}

/** What to show for a message: its text, or the kind of media when there is no text (media is not downloaded). */
export function messageText(m: Pick<GroupMessage, 'body' | 'message_type'>): string {
  const body = m.body.trim()
  if (body) return body
  const label = TYPE_LABEL[m.message_type]
  return label ? `[${label}]` : ''
}

export function authorLabel(m: Pick<GroupMessage, 'author_name' | 'from_me'>): string {
  if (m.from_me) return 'Você'
  return m.author_name.trim() || 'Participante'
}

/** One line for the group list: "Autor: texto". */
export function groupPreview(g: Pick<Group, 'last_message'>): string {
  const lm = g.last_message
  if (!lm) return 'Sem mensagens'
  const text = messageText({ body: lm.preview, message_type: lm.message_type }).replace(/\s+/g, ' ')
  return `${authorLabel(lm)}: ${text}`
}

/** Oldest first, de-duplicated by id (refetching paged results can overlap), ties broken by id. */
export function sortGroupMessages(messages: GroupMessage[]): GroupMessage[] {
  const byId = new Map<string, GroupMessage>()
  for (const m of messages) byId.set(m.id, m)
  return [...byId.values()].sort((a, b) => {
    const t = new Date(a.sent_at).getTime() - new Date(b.sent_at).getTime()
    return t !== 0 ? t : a.id < b.id ? -1 : a.id > b.id ? 1 : 0
  })
}
