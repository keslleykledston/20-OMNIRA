import axios from 'axios'
import { API_BASE } from './config'
import { authHeaders, getTenantId, handleUnauthorized, isUnauthorized } from './session'

// Mirrors internal/communities/adapters (ADR-0061). A Community is a purely organizational grouping of
// wa_groups/conversations — it never grants access on its own; RLS of the underlying group/conversation
// alone decides what a person can read.
export type OperationalType = 'direct' | 'outsourced_isp' | 'client_group' | 'monitoring' | 'internal' | 'unclassified'

export const OPERATIONAL_TYPE_LABEL: Record<OperationalType, string> = {
  direct: 'Atendimento direto',
  outsourced_isp: 'Atendimento terceirizado',
  client_group: 'Grupos de um cliente',
  monitoring: 'Monitoramento',
  internal: 'Interno',
  unclassified: 'Não classificado',
}

export interface Community {
  id: string
  name: string
  description: string
  icon: string
  color: string
  operational_type: OperationalType
  primary_account_id: string | null
  primary_account_name: string | null
  contract_reference: string
  sort_order: number
  status: 'active' | 'archived'
  created_at: string
  updated_at: string
}

export type ItemClassification = 'primary' | 'secondary'
export type ItemOrigin = 'manual' | 'rule' | 'import' | 'ai_suggested_approved'

export interface CommunityItemLink {
  id: string
  community_id: string
  group_id: string | null
  conversation_id: string | null
  classification: ItemClassification
  origin: ItemOrigin
  status: 'active' | 'removed'
  created_at: string
}

export interface UnclassifiedGroup {
  group_id: string
  name: string
}

export interface CommunityItemView {
  id: string
  kind: 'group' | 'conversation'
  item_id: string
  name: string
  classification: ItemClassification
}

export interface CommunityPreference {
  community_id: string
  is_favorite: boolean
  is_expanded: boolean
  custom_sort_order: number | null
}

export interface CommunityIndicators {
  community_id: string
  open: number
  in_progress: number
  waiting: number
  resolved: number
  sla_at_risk: number
  sla_breached: number
  linked_groups: number
  linked_conversations: number
}

export type ResolveContextStatus = 'resolved' | 'ambiguous' | 'no_access'

export interface ResolvedContext {
  status: ResolveContextStatus
  community_id?: string
  community_name?: string
  account_id?: string
  account_name?: string
  contract_reference?: string
  reason?: string
}

export interface OpenAttendanceRequest {
  contact_id?: string
  phone_e164?: string
  display_name?: string
  subject: string
}

export interface OpenAttendanceResult {
  conversation_id: string
  conversation_created: boolean
  ticket_id: string
  ticket_created: boolean
}

const base = () => `${API_BASE}/tenants/${getTenantId()}/communities`

async function call<T>(fn: () => Promise<{ data: T }>): Promise<T> {
  try {
    return (await fn()).data
  } catch (err) {
    if (isUnauthorized(err)) handleUnauthorized()
    throw err
  }
}

export const communitiesAPI = {
  list: (status: 'active' | 'archived' | 'all' = 'active', search?: string) =>
    call<Community[]>(() => axios.get(base(), { headers: authHeaders(), params: { status, ...(search ? { search } : {}) } })),
  get: (id: string) => call<Community>(() => axios.get(`${base()}/${id}`, { headers: authHeaders() })),
  create: (input: { name: string; operational_type?: OperationalType; description?: string; primary_account_id?: string | null; contract_reference?: string }) =>
    call<Community>(() => axios.post(base(), input, { headers: authHeaders() })),
  update: (id: string, input: Partial<{ name: string; description: string; operational_type: OperationalType; primary_account_id: string | null; contract_reference: string; sort_order: number }>) =>
    call<Community>(() => axios.patch(`${base()}/${id}`, input, { headers: authHeaders() })),
  archive: (id: string) => call<void>(() => axios.post(`${base()}/${id}/archive`, {}, { headers: authHeaders() })),

  listUnclassified: () => call<UnclassifiedGroup[]>(() => axios.get(`${base()}/unclassified`, { headers: authHeaders() })),
  listItems: (communityId: string) => call<CommunityItemView[]>(() => axios.get(`${base()}/${communityId}/items`, { headers: authHeaders() })),
  linkGroup: (communityId: string, groupId: string, classification: ItemClassification = 'secondary') =>
    call<CommunityItemLink>(() => axios.post(`${base()}/${communityId}/items`, { group_id: groupId, classification }, { headers: authHeaders() })),
  linkConversation: (communityId: string, conversationId: string, classification: ItemClassification = 'secondary') =>
    call<CommunityItemLink>(() => axios.post(`${base()}/${communityId}/items`, { conversation_id: conversationId, classification }, { headers: authHeaders() })),
  reclassify: (linkId: string, classification: ItemClassification) =>
    call<CommunityItemLink>(() => axios.patch(`${base()}/items/${linkId}`, { classification }, { headers: authHeaders() })),
  unlink: (linkId: string) => call<void>(() => axios.delete(`${base()}/items/${linkId}`, { headers: authHeaders() })),

  listPreferences: () => call<CommunityPreference[]>(() => axios.get(`${base()}/preferences`, { headers: authHeaders() })),
  setPreference: (communityId: string, input: Partial<{ is_favorite: boolean; is_expanded: boolean; custom_sort_order: number | null }>) =>
    call<CommunityPreference>(() => axios.put(`${base()}/${communityId}/preferences`, input, { headers: authHeaders() })),

  indicators: (communityId: string) => call<CommunityIndicators>(() => axios.get(`${base()}/${communityId}/indicators`, { headers: authHeaders() })),

  resolveContext: (by: { groupId: string } | { conversationId: string }) =>
    call<ResolvedContext>(() =>
      axios.get(`${base()}/resolve-context`, {
        headers: authHeaders(),
        params: 'groupId' in by ? { group_id: by.groupId } : { conversation_id: by.conversationId },
      }),
    ),

  // ADR-0061 Decisão 2: a única forma de um grupo ganhar fila/SLA — clique explícito do agente.
  openAttendanceFromGroup: (groupId: string, input: OpenAttendanceRequest) =>
    call<OpenAttendanceResult>(() => axios.post(`${API_BASE}/tenants/${getTenantId()}/groups/${groupId}/attendances`, input, { headers: authHeaders() })),
}

export function communityErrorMessage(err: unknown): string {
  const response = (err as { response?: { status?: number; data?: unknown } })?.response
  const body = typeof response?.data === 'string' ? response.data : ''
  switch (response?.status) {
    case 400:
      return body || 'Dados inválidos.'
    case 403:
      return 'Você não tem permissão para esta ação em Comunidades.'
    case 404:
      return 'Não encontrado.'
    case 409:
      return 'Já existe um vínculo principal, ou este item já está vinculado a esta comunidade.'
    default:
      return 'Não foi possível concluir. Tente novamente.'
  }
}
