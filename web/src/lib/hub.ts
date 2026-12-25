import axios from 'axios'
import { API_BASE } from './config'
import { authHeaders } from './session'
import { MAX_ATTACHMENT_BYTES, type UploadedAttachment } from './attachments'
import { heicToJpeg } from './heic'
import type { AccountRef, GroupPurpose } from './groups'
import type { ConversationCapabilities } from '../types/api'

// Mirrors the Hub schemas in contracts/openapi/omnira-v1.yaml (GET /hubs, /hubs/{id}/inbox, /hubs/{id}/inbox/{item}, POST .../claim and .../messages).
// The Hub API is feature-flagged on the server: when it is off the routes do not exist and /hubs answers 404.

export interface HubSummary {
  id: string
  name: string
  role: 'hub_agent' | 'hub_admin'
  // Only whether to offer the company screen. The server decides every request again.
  can_manage_companies?: boolean
  // Same for the Access panel (people and permissions): offered to hub admins when the server mounts it.
  can_manage_access?: boolean
  // At least one instance where the contract delegates channel/integration management to this person (ADR-0038 phase 3).
  can_manage_instances?: boolean
  // At least one instance where the contract delegates the 'groups' scope to this person specifically (ADR-0059). Unlike
  // can_manage_instances, this does NOT light up for a contract that only delegates channels/integrations.
  can_manage_groups?: boolean
  // OMNIRA_HUB_LEGACY_INBOX_ENABLED as the server reads it. Absent (older server) = on; false = the legacy text inbox answers 410 and is not shown.
  legacy_inbox_enabled?: boolean
}

export interface HubInboxItem {
  id: string
  tenant_id: string
  tenant_name: string
  conversation_id: string
  queue_id?: string
  customer_name: string
  channel: string
  status: string
  priority: 'low' | 'normal' | 'high' | 'urgent' | string
  sla_due_at?: string
  last_activity_at?: string
  unread_count: number
  // Relative to the caller; the server never names another operator. Mirrors the projection (reconciled periodically): opening the item reads the live value.
  assignment?: 'none' | 'me' | 'other'
  // F8/B2, all optional (an older server omits them and the row is what it was). With the company's inbox_group_views ON (page.views_enabled[tenant_id]) unread_count is the
  // CALLER's own, capped at 20 in the Hub (unread_capped says it was cut).
  unread_capped?: boolean
  // the team's open reply obligations, capped at 99; only while the company's group_reply_obligations switch is ON
  open_reply_obligations?: number
  // what the server allows on this conversation for this agent; display only. Absent = the actions of before.
  capabilities?: ConversationCapabilities
}

// The tabs of the Hub inbox, like the tenant inbox's: the queue of pending attendances (waiting), the ones I hold (mine), everything not
// finalized (open) and the history (closed). They only NARROW what the server shows; the server decides what exists for the caller.
export type HubSegment = 'open' | 'waiting' | 'mine' | 'closed'

export interface HubSegmentCounts {
  open: number
  waiting: number
  mine: number
  closed: number
}

// A company the signed-in person may serve through the hub; feeds the inbox filter. Describes, never authorizes.
export interface HubCompanyOption {
  id: string
  name: string
  // The full workspace of this company may be opened for this person (ADR-0040). Display only: the server decides every request again.
  full_context?: boolean
  // The numbers of the company's tab: attendances not finalized, and how many of them wait for an answer. Display only.
  open?: number
  unanswered?: number
}

export interface HubInboxPage {
  items: HubInboxItem[]
  companies?: HubCompanyOption[]
  has_more: boolean
  next_cursor?: string
  count: number
  limit: number
  // First page only; narrowed by the company filter, not by the segment or the search.
  counts?: HubSegmentCounts
  // F8/B2: by company (tenant id) of the page, whether its inbox_group_views switch is ON. Absent on an older server.
  views_enabled?: Record<string, boolean>
}

export interface HubMessage {
  id: string
  direction: 'inbound' | 'outbound'
  message_type: string
  body: string
  status: string
  created_at: string
  // a WhatsApp group's message only (ADR-0062): who wrote it, the number masked by the server
  in_group?: boolean
  author_participant_id?: string
  author_name?: string
  author_phone?: string
}

export interface HubItemDetail {
  item: HubInboxItem
  tenant: { id: string; name: string }
  access: { source: string; hub_id?: string; grant_id?: string; can_reply?: boolean; can_finalize?: boolean; keys?: string[]; service_keys?: string[] }
  // assignment is relative to the caller: the server never names another operator. group: a WhatsApp group's, which needs no holder to be answered
  conversation: { id: string; status: string; title?: string; created_at: string; assignment?: 'none' | 'me' | 'other'; group?: boolean }
  messages: HubMessage[]
}

const enc = encodeURIComponent

export const hubAPI = {
  // [] when the Hub is not available (404: flag off); any other failure throws so the page can say so.
  mine: async (): Promise<HubSummary[]> => {
    try {
      const r = await axios.get<{ items: HubSummary[] }>(`${API_BASE}/hubs`, { headers: authHeaders() })
      return r.data.items ?? []
    } catch (err) {
      if ((err as { response?: { status?: number } })?.response?.status === 404) return []
      throw err
    }
  },
  // `companies` only NARROWS the caller's authorized view (empty = all of it); the server never widens because of it.
  // `segment` and `search` narrow the page too (the server refuses an unknown segment and a search over 80 characters). `include` asks for the counters
  // (they cost a count on the server, so nobody gets them unasked): `counts` = the numbers of the page's tabs (first page), `company_counts` = the number of each company's tab.
  inbox: (hubId: string, cursor?: string, companies: string[] = [], limit = 30, segment?: HubSegment, search = '', include?: 'counts' | 'company_counts'): Promise<HubInboxPage> =>
    axios
      .get<HubInboxPage>(`${API_BASE}/hubs/${enc(hubId)}/inbox`, {
        headers: authHeaders(),
        params: {
          limit,
          ...(cursor ? { cursor } : {}),
          ...(companies.length ? { companies: companies.join(',') } : {}),
          ...(segment ? { segment } : {}),
          ...(search.trim() ? { q: search.trim().slice(0, 80) } : {}),
          ...(include ? { include } : {}),
        },
      })
      .then((r) => r.data),
  item: (hubId: string, itemId: string): Promise<HubItemDetail> =>
    axios.get<HubItemDetail>(`${API_BASE}/hubs/${enc(hubId)}/inbox/${enc(itemId)}`, { headers: authHeaders() }).then((r) => r.data),
}

export interface HubWriteTenant {
  id: string
  name: string
}

export interface HubClaimResult {
  item_id: string
  conversation_id: string
  changed: boolean
  tenant: HubWriteTenant
}

export interface HubReplyResult {
  id: string
  conversation_id: string
  status: string
  tenant: HubWriteTenant
}

export interface TransferCandidate {
  user_id: string
  name: string
  email: string
  /** Open conversations the person already holds in this hub. */
  load: number
}

export interface HubTransferResult {
  conversation_id: string
  /** null = given back to the queue */
  assigned_to: string | null
  tenant: HubWriteTenant
}

// Writes. `expectedTenantId` is the company the screen is SHOWING. It authorizes nothing: the server derives the tenant
// from the item and answers 409 if the two differ, so a stale or confused screen can never speak as another company.
export const hubWriteAPI = {
  claim: (hubId: string, itemId: string, expectedTenantId: string): Promise<HubClaimResult> =>
    axios
      .post<HubClaimResult>(`${API_BASE}/hubs/${enc(hubId)}/inbox/${enc(itemId)}/claim`, { expected_tenant_id: expectedTenantId }, { headers: authHeaders() })
      .then((r) => r.data),
  // ADR-0038 phase 4: hand the conversation to another person of the hub who may answer this instance, or give it back to the queue.
  candidates: (hubId: string, itemId: string, expectedTenantId: string): Promise<TransferCandidate[]> =>
    axios
      .get<{ items: TransferCandidate[] }>(`${API_BASE}/hubs/${enc(hubId)}/inbox/${enc(itemId)}/transfer-candidates`, {
        headers: authHeaders(),
        params: { expected_tenant_id: expectedTenantId },
      })
      .then((r) => r.data.items),
  transfer: (hubId: string, itemId: string, expectedTenantId: string, toUserId: string | null): Promise<HubTransferResult> =>
    axios
      .post<HubTransferResult>(`${API_BASE}/hubs/${enc(hubId)}/inbox/${enc(itemId)}/transfer`, { expected_tenant_id: expectedTenantId, to_user_id: toUserId }, { headers: authHeaders() })
      .then((r) => r.data),
  // `attachmentId`: a file uploaded through uploadAttachment (ADR-0024); `text` is then its caption.
  reply: (hubId: string, itemId: string, expectedTenantId: string, text: string, idempotencyKey: string, attachmentId?: string): Promise<HubReplyResult> =>
    axios
      .post<HubReplyResult>(
        `${API_BASE}/hubs/${enc(hubId)}/inbox/${enc(itemId)}/messages`,
        { expected_tenant_id: expectedTenantId, text, ...(attachmentId ? { attachment_id: attachmentId } : {}) },
        { headers: { ...authHeaders(), 'Idempotency-Key': idempotencyKey } },
      )
      .then((r) => r.data),
  // What the composer may offer on the item's line (a Hub agent cannot read the company's channel settings: the server answers).
  channel: (hubId: string, itemId: string, expectedTenantId: string): Promise<HubChannel> =>
    axios
      .get<HubChannel>(`${API_BASE}/hubs/${enc(hubId)}/inbox/${enc(itemId)}/channel`, { headers: authHeaders(), params: { expected_tenant_id: expectedTenantId } })
      .then((r) => r.data),
  // ADR-0024 x ADR-0040: a Hub agent's files. The server validates, cleans and scans them like a member's.
  uploadAttachment: async (hubId: string, itemId: string, expectedTenantId: string, original: File): Promise<UploadedAttachment> => {
    const file = await heicToJpeg(original);
    if (file.size > MAX_ATTACHMENT_BYTES) return Promise.reject(Object.assign(new Error('too large'), { response: { status: 413, data: '' } }));
    const form = new FormData();
    form.append('file', file, file.name);
    return axios
      .post<UploadedAttachment>(`${API_BASE}/hubs/${enc(hubId)}/inbox/${enc(itemId)}/attachments`, form, { headers: authHeaders(), params: { expected_tenant_id: expectedTenantId } })
      .then((r) => r.data);
  },
  /** Best effort: the server also expires unsent uploads on its own. */
  removeAttachment: async (hubId: string, itemId: string, expectedTenantId: string, attachmentId: string): Promise<void> => {
    try {
      await axios.delete(`${API_BASE}/hubs/${enc(hubId)}/inbox/${enc(itemId)}/attachments/${enc(attachmentId)}`, { headers: authHeaders(), params: { expected_tenant_id: expectedTenantId } });
    } catch {
      /* expires on its own */
    }
  },
}

/** The line of an item as the composer needs it (same shape the member's /channel answers). */
export interface HubChannel {
  provider?: string
  can_send_text: boolean
  can_send_media: boolean
  window_required: boolean
  window_open: boolean
  window_expires_at?: string
}

// The write routes answer with plain text. One sentence per case, in the operator's words.
export function describeHubWriteError(err: unknown): string {
  const e = err as { response?: { status?: number; data?: unknown } }
  const status = e?.response?.status
  const body = typeof e?.response?.data === 'string' ? e.response.data : ''
  switch (status) {
    case 403:
      return 'Seu acesso a esta instância é somente leitura.'
    case 404:
      return 'Esta conversa não está mais disponível para você no Hub: o acesso pode ter sido encerrado ou o contato foi classificado como interno (nesse caso ela fica só na caixa da empresa).'
    case 409:
      if (body.includes('another agent')) return 'Esta conversa já está com outro operador.'
      if (body.includes('not available')) return 'Essa pessoa não pode receber esta conversa agora (sem acesso para responder nesta instância).'
      if (body.includes('not yours')) return 'Só quem está com a conversa pode transferi-la.'
      if (body.includes('claim')) return 'Assuma esta conversa antes de responder.'
      if (body.includes('window')) return 'Janela de 24 h fechada: só mensagem de template até o cliente escrever de novo.'
      if (body.includes('finalized')) return 'Este atendimento foi finalizado.'
      if (body.includes('no active text channel')) return 'Esta conversa não tem um canal ativo para enviar (a empresa não tem uma linha conectada).'
      if (body.includes('company')) return 'A instância exibida não é a desta conversa. Recarregue a tela.'
      return 'A conversa mudou, tente novamente.'
    case 400:
    case 422:
      return body || 'Mensagem inválida.'
    default:
      return 'Não foi possível concluir a ação.'
  }
}

// ---- Control plane (ADR-0038): companies of a Hub. Only an active platform operator who administers the hub is answered;
// everyone else gets 404. The API is behind OMNIRA_HUB_ADMIN_API_ENABLED.

export interface HubCapability {
  key: string
  label: string
  description: string
  gates: string
}

export type ManagementScope = 'channels' | 'integrations' | 'groups'

export const MANAGEMENT_SCOPE_LABEL: Record<ManagementScope, string> = {
  channels: 'Canais de atendimento',
  integrations: 'Integrações de retaguarda',
  groups: 'Organização de grupos',
}

export interface HubCompany {
  id: string
  legal_name: string
  trade_name: string
  display_name: string
  status: 'active' | 'suspended' | string
  contract_status: string
  capabilities: Record<string, boolean>
  channels: number
  integrations: number
  open_conversations: number
  agents: number
  /** What the contract delegates the Hub to manage in this instance. Absent from older servers. */
  management_scopes?: ManagementScope[]
  /** Which queues of the instance the Hub serves (migration 000219). Absent from older servers. */
  queue_scope?: HubQueueScope
  /** Every queue of the instance (to choose specific queues). Absent from older servers. */
  queues?: HubQueueRef[]
  created_at: string
  /** Only in the answer of a creation that named a first administrator: always 'requested', whether the e-mail had an account or not. */
  initial_admin?: 'requested'
}

/** all = every queue (explicit choice); listed = only queue_ids; none = no queue (default of a new instance); legacy_all = predates the choice, needs review. */
export interface HubQueueScope {
  mode: 'all' | 'listed' | 'none' | 'legacy_all'
  queue_ids: string[]
  needs_review: boolean
}

export type HubQueueScopeChoice = { mode: 'all' | 'none' } | { mode: 'listed'; queue_ids: string[] }

export interface HubCompanyList {
  items: HubCompany[]
  capabilities: HubCapability[]
}

export interface NewCompany {
  legal_name: string
  trade_name?: string
  tax_id?: string
  initial_admin_email?: string
}

export const hubAdminAPI = {
  companies: (hubId: string): Promise<HubCompanyList> =>
    axios.get<HubCompanyList>(`${API_BASE}/hubs/${enc(hubId)}/companies`, { headers: authHeaders() }).then((r) => r.data),
  create: (hubId: string, body: NewCompany, idempotencyKey: string): Promise<HubCompany> =>
    axios
      .post<HubCompany>(`${API_BASE}/hubs/${enc(hubId)}/companies`, body, { headers: { ...authHeaders(), 'Idempotency-Key': idempotencyKey } })
      .then((r) => r.data),
  update: (hubId: string, tenantId: string, body: { status?: 'active' | 'suspended'; capabilities?: Record<string, boolean>; management_scopes?: ManagementScope[]; queue_scope?: HubQueueScopeChoice }): Promise<HubCompany> =>
    axios.patch<HubCompany>(`${API_BASE}/hubs/${enc(hubId)}/companies/${enc(tenantId)}`, body, { headers: authHeaders() }).then((r) => r.data),
}

export function describeHubAdminError(err: unknown): string {
  const e = err as { response?: { status?: number; data?: unknown } }
  const status = e?.response?.status
  const body = typeof e?.response?.data === 'string' ? e.response.data.replace(/^companies: invalid request: /, '').trim() : ''
  switch (status) {
    case 404:
      return 'Você não tem permissão para gerenciar instâncias neste Hub (ou a instância não é deste Hub).'
    case 400:
      return 'Pedido inválido. Recarregue a tela e tente de novo.'
    case 422:
      return body || 'Os dados informados não foram aceitos.'
    default:
      return 'Não foi possível concluir a ação.'
  }
}

// ---- Access panel (ADR-0039): instances (companies), their administrators, the hub's agents and what each may do where.
// Only an active admin of the hub is answered; everyone else gets 404. Behind OMNIRA_HUB_ACCESS_API_ENABLED.

export type AccessMode = 'none' | 'read' | 'reply'

export interface AccessPerson {
  user_id: string
  email: string
  name: string
}

export interface AccessInstance {
  tenant_id: string
  name: string
  tenant_status: string
  contract_status: string
  admins: AccessPerson[]
  direct_agents: number
  hub_agents: number
  management_scopes?: ManagementScope[]
  /** Which queues the contract lets the Hub serve here (what "ler"/"responder" reach). Absent from older servers. */
  queue_scope?: HubQueueScope
  /** Names of the queues a listed scope names. */
  queues?: HubQueueRef[]
  /** Keys of the two modes the contract's ceiling does not delegate (a mode is written only inside it). */
  ceiling_missing?: string[]
}

export interface HubQueueRef {
  id: string
  name: string
}

export interface AccessGrant {
  tenant_id: string
  mode: 'read' | 'reply'
  can_manage?: boolean
  valid_until?: string
  /** The grant's permission keys (cut again by the contract's ceiling). */
  keys?: string[]
  /** Migration 000229 gave this old grant only what the Hub inbox already let it do; an administrator decides. */
  review_pending?: boolean
  /** Keys of the mode NOT given (new resources such as files and the contact card, or outside the ceiling). */
  review_withheld?: string[]
}

/** Plain words for the keys the Access panel talks about. */
export const SERVING_KEY_LABEL: Record<string, string> = {
  'conversation.read': 'ver as conversas',
  'conversation.claim': 'assumir conversas',
  'conversation.reply': 'responder',
  'conversation.transfer': 'transferir para colega',
  'conversation.finalize': 'finalizar atendimento',
  'media.read': 'abrir anexos recebidos',
  'contact.read': 'ver a ficha do contato',
  'group.read': 'grupos de WhatsApp',
}

export function servingKeyLabels(keys: string[] | undefined): string {
  return (keys ?? []).map((k) => SERVING_KEY_LABEL[k] ?? k).join(', ')
}

export interface AccessAgent extends AccessPerson {
  hub_role: 'hub_agent' | 'hub_admin'
  grants: AccessGrant[]
  direct_instances: string[]
  instances: number
}

/** Access picked for a person who may not have an account yet; it is applied at their first sign-in (ADR-0039 §3.10). */
export interface AccessInvitation {
  id: string
  email: string
  access: { tenant_id: string; mode: 'read' | 'reply' }[]
  created_at: string
  expires_at: string
}

export interface AccessOverview {
  hub_id: string
  hub_name: string
  instances: AccessInstance[]
  agents: AccessAgent[]
  /** Not yet applied. Absent from older servers. */
  invitations?: AccessInvitation[]
}

export interface InviteResult {
  /** `applied`: the account existed and the access is already in the table. `pending`: kept until the first sign-in. */
  status: 'applied' | 'pending'
  expires_at?: string
}

export const hubAccessAPI = {
  overview: (hubId: string): Promise<AccessOverview> =>
    axios.get<AccessOverview>(`${API_BASE}/hubs/${enc(hubId)}/access`, { headers: authHeaders() }).then((r) => r.data),
  addAgent: (hubId: string, email: string): Promise<AccessPerson> =>
    axios.post<AccessPerson>(`${API_BASE}/hubs/${enc(hubId)}/access/agents`, { email }, { headers: authHeaders() }).then((r) => r.data),
  invite: (hubId: string, email: string, access: { tenant_id: string; mode: 'read' | 'reply' }[]): Promise<InviteResult> =>
    axios.post<InviteResult>(`${API_BASE}/hubs/${enc(hubId)}/access/invitations`, { email, access }, { headers: authHeaders() }).then((r) => r.data),
  revokeInvitation: (hubId: string, id: string): Promise<void> =>
    axios.delete(`${API_BASE}/hubs/${enc(hubId)}/access/invitations/${enc(id)}`, { headers: authHeaders() }).then(() => undefined),
  removeAgent: (hubId: string, userId: string): Promise<void> =>
    axios.delete(`${API_BASE}/hubs/${enc(hubId)}/access/agents/${enc(userId)}`, { headers: authHeaders() }).then(() => undefined),
  keepReviewed: (hubId: string, userId: string, tenantId: string): Promise<void> =>
    axios.post(`${API_BASE}/hubs/${enc(hubId)}/access/agents/${enc(userId)}/instances/${enc(tenantId)}/review/keep`, {}, { headers: authHeaders() }).then(() => undefined),
  setAccess: (hubId: string, userId: string, tenantId: string, mode: AccessMode, validUntil?: string | null): Promise<void> =>
    axios
      .put(`${API_BASE}/hubs/${enc(hubId)}/access/agents/${enc(userId)}/instances/${enc(tenantId)}`, { mode, valid_until: validUntil ?? null }, { headers: authHeaders() })
      .then(() => undefined),
  setManage: (hubId: string, userId: string, tenantId: string, canManage: boolean): Promise<void> =>
    axios
      .put(`${API_BASE}/hubs/${enc(hubId)}/access/agents/${enc(userId)}/instances/${enc(tenantId)}/management`, { can_manage: canManage }, { headers: authHeaders() })
      .then(() => undefined),
  addAdmin: (hubId: string, tenantId: string, email: string): Promise<AccessPerson> =>
    axios.post<AccessPerson>(`${API_BASE}/hubs/${enc(hubId)}/access/instances/${enc(tenantId)}/admins`, { email }, { headers: authHeaders() }).then((r) => r.data),
  removeAdmin: (hubId: string, tenantId: string, userId: string): Promise<void> =>
    axios.delete(`${API_BASE}/hubs/${enc(hubId)}/access/instances/${enc(tenantId)}/admins/${enc(userId)}`, { headers: authHeaders() }).then(() => undefined),
}

export function describeHubAccessError(err: unknown): string {
  const e = err as { response?: { status?: number; data?: unknown } }
  const status = e?.response?.status
  const body = typeof e?.response?.data === 'string' ? e.response.data.replace(/^access: invalid request: /, '').replace(/^provisioning: invalid request: /, '').trim() : ''
  switch (status) {
    case 404:
      return 'Você não administra este Hub, ou a pessoa/instância não pertence a ele.'
    case 400:
      return 'Pedido inválido. Recarregue a tela e tente de novo.'
    case 422:
      return body || 'Os dados informados não foram aceitos.'
    default:
      return 'Não foi possível concluir a ação.'
  }
}

/** An instance the signed-in person may manage through a hub, with the scopes they may use there (ADR-0038 phase 3). */
export interface ManagedInstance {
  tenant_id: string
  name: string
  scopes: ManagementScope[]
}

export const hubManageAPI = {
  managed: (hubId: string): Promise<ManagedInstance[]> =>
    axios.get<{ items: ManagedInstance[] }>(`${API_BASE}/hubs/${enc(hubId)}/managed`, { headers: authHeaders() }).then((r) => r.data.items),
}

// ---- Work pools (ADR-0038 phase 4): who answers for which instance and how new conversations are distributed. Hub admins only.

export type PoolDistribution = 'manual' | 'round_robin'

export interface PoolMember {
  user_id: string
  email: string
  name: string
  max_open: number
  /** Unfinished conversations the person holds in this hub's instances. */
  load: number
}

export interface PoolInstance {
  tenant_id: string
  name: string
  queue_id?: string
}

export interface WorkPool {
  id: string
  name: string
  description: string
  distribution: PoolDistribution
  members: PoolMember[]
  instances: PoolInstance[]
}

export const hubPoolsAPI = {
  list: (hubId: string): Promise<WorkPool[]> =>
    axios.get<{ items: WorkPool[] }>(`${API_BASE}/hubs/${enc(hubId)}/pools`, { headers: authHeaders() }).then((r) => r.data.items),
  create: (hubId: string, name: string, distribution: PoolDistribution): Promise<WorkPool> =>
    axios.post<WorkPool>(`${API_BASE}/hubs/${enc(hubId)}/pools`, { name, distribution }, { headers: authHeaders() }).then((r) => r.data),
  update: (hubId: string, poolId: string, body: { name?: string; distribution?: PoolDistribution }): Promise<void> =>
    axios.patch(`${API_BASE}/hubs/${enc(hubId)}/pools/${enc(poolId)}`, body, { headers: authHeaders() }).then(() => undefined),
  remove: (hubId: string, poolId: string): Promise<void> =>
    axios.delete(`${API_BASE}/hubs/${enc(hubId)}/pools/${enc(poolId)}`, { headers: authHeaders() }).then(() => undefined),
  setMembers: (hubId: string, poolId: string, members: { user_id: string; max_open: number }[]): Promise<void> =>
    axios.put(`${API_BASE}/hubs/${enc(hubId)}/pools/${enc(poolId)}/members`, { members }, { headers: authHeaders() }).then(() => undefined),
  setInstances: (hubId: string, poolId: string, instances: { tenant_id: string; queue_id?: string }[]): Promise<void> =>
    axios.put(`${API_BASE}/hubs/${enc(hubId)}/pools/${enc(poolId)}/instances`, { instances }, { headers: authHeaders() }).then(() => undefined),
}

export function describeHubPoolError(err: unknown): string {
  const e = err as { response?: { status?: number; data?: unknown } }
  const body = typeof e?.response?.data === 'string' ? e.response.data.replace(/^distribution: (invalid request|conflict|not found): /, '').trim() : ''
  switch (e?.response?.status) {
    case 404:
      return 'Você não administra este Hub, ou a pessoa/instância não pertence a ele.'
    case 409:
      return 'Outra equipe já atende essa instância (ou fila). Tire-a de lá primeiro.'
    case 422:
      return body || 'Confira os dados.'
    default:
      return 'Não foi possível salvar.'
  }
}

// ---- Group organizer (ADR-0059, Gate 2): catalog, tenant links and B2B relationships. Metadata only — never messages,
// never members, never WhatsApp content. Behind OMNIRA_GROUP_ORGANIZER_ENABLED; a contract needs the 'groups' scope
// specifically (see can_manage_groups above). Mirrors contracts/omnira-v1.yaml.

export type GroupLinkRole = 'consumer' | 'supplier' | 'operator' | 'partner' | 'observer'

export const GROUP_LINK_ROLE_LABEL: Record<GroupLinkRole, string> = {
  consumer: 'Consumidor',
  supplier: 'Fornecedor',
  operator: 'Operador',
  partner: 'Parceiro',
  observer: 'Observador',
}

export interface GroupCatalogEntry {
  id: string
  hub_id: string
  source_tenant_id: string
  source_channel_connection_id: string
  provider_group_id: string
  display_name: string
  source_state: 'available' | 'stale' | 'unavailable' | 'archived'
  version: number
  created_at: string
  updated_at: string
  last_seen_at: string
}

// Tenant-side classification of a catalog entry's real WhatsApp group (wa_groups.purpose) plus the CRM
// account it is linked to, if any — read only here; set on the tenant's own Groups page.
export interface GroupRelationshipContext {
  hub_group_id: string
  // The real wa_groups.id — lets the page call the tenant's own existing group-account-link endpoint
  // directly (GroupAccountLinkModal), never a new write path through the Hub.
  wa_group_id: string
  purpose: GroupPurpose
  account_id?: string
  account_display_name?: string
  // Every OTHER client this group also concerns (ADR-0059 addendum 8, e.g. a "swap"/peering group) —
  // never the primary above, always present, empty when there are none.
  additional_accounts: AccountRef[]
}

export interface GroupLink {
  id: string
  hub_id: string
  hub_group_id: string
  tenant_id: string
  role: GroupLinkRole
  status: 'active' | 'revoked'
  assigned_by?: string
  assigned_at: string
  revoked_by?: string
  revoked_at?: string
  version: number
  created_at: string
  updated_at: string
}

export interface GroupRelationship {
  id: string
  hub_id: string
  consumer_tenant_id: string
  supplier_tenant_id: string
  service_kind: string
  service_reference: string
  status: 'active' | 'suspended' | 'revoked'
  valid_from: string
  valid_until?: string
  created_at: string
  updated_at: string
}

export interface DiscoveredGroup {
  provider_group_id: string
  name: string
}

export interface DiscoveredConnection {
  id: string
  channel: string
  provider: string
  external_number_id: string
  status: 'pending' | 'active' | 'degraded' | 'disconnected' | 'revoked'
}

export const groupOrganizerAPI = {
  // The tenant's WhatsApp channel connections — never secret_ref, never anything from channel_credentials.
  discoverConnections: (hubId: string, sourceTenantId: string): Promise<DiscoveredConnection[]> =>
    axios
      .get<{ items: DiscoveredConnection[] }>(`${API_BASE}/hubs/${enc(hubId)}/groups/discover-connections`, {
        headers: authHeaders(),
        params: { source_tenant_id: sourceTenantId },
      })
      .then((r) => r.data.items),
  // Groups wa_groups already knows about for one tenant's connection — never enabled, never a message.
  // A group the tenant's own team has never opened once in their own Groups page will not appear yet.
  discover: (hubId: string, sourceTenantId: string, sourceChannelConnectionId: string): Promise<DiscoveredGroup[]> =>
    axios
      .get<{ items: DiscoveredGroup[] }>(`${API_BASE}/hubs/${enc(hubId)}/groups/discover`, {
        headers: authHeaders(),
        params: { source_tenant_id: sourceTenantId, source_channel_connection_id: sourceChannelConnectionId },
      })
      .then((r) => r.data.items),
  catalog: (hubId: string): Promise<GroupCatalogEntry[]> =>
    axios.get<{ items: GroupCatalogEntry[] }>(`${API_BASE}/hubs/${enc(hubId)}/groups/catalog`, { headers: authHeaders(), params: { limit: 200 } }).then((r) => r.data.items),
  upsertCatalogEntry: (
    hubId: string,
    body: { source_tenant_id: string; source_channel_connection_id: string; provider_group_id: string; display_name: string },
  ): Promise<GroupCatalogEntry> => axios.post<GroupCatalogEntry>(`${API_BASE}/hubs/${enc(hubId)}/groups/catalog`, body, { headers: authHeaders() }).then((r) => r.data),
  links: (hubId: string, groupId: string): Promise<GroupLink[]> =>
    axios.get<{ items: GroupLink[] }>(`${API_BASE}/hubs/${enc(hubId)}/groups/catalog/${enc(groupId)}/links`, { headers: authHeaders() }).then((r) => r.data.items),
  // Every link of every catalog group, in one call — what the Organizer page actually renders with.
  // Use this instead of calling links() once per catalog entry: that N+1 pattern was fine for a handful
  // of manually-added groups, but autodiscovery (ADR-0059 addendum) can grow the catalog to dozens on its
  // own, and that many concurrent requests queued the environment's DB pool and hung the page indefinitely.
  linksForHub: (hubId: string): Promise<GroupLink[]> =>
    axios.get<{ items: GroupLink[] }>(`${API_BASE}/hubs/${enc(hubId)}/groups/links`, { headers: authHeaders() }).then((r) => r.data.items),
  // Read-only tenant-side classification (purpose + linked CRM account name) of every catalog entry, in one call.
  classification: (hubId: string): Promise<GroupRelationshipContext[]> =>
    axios.get<{ items: GroupRelationshipContext[] }>(`${API_BASE}/hubs/${enc(hubId)}/groups/classification`, { headers: authHeaders() }).then((r) => r.data.items),
  createLink: (hubId: string, groupId: string, tenantId: string, role: GroupLinkRole, idempotencyKey: string): Promise<GroupLink> =>
    axios
      .post<GroupLink>(
        `${API_BASE}/hubs/${enc(hubId)}/groups/catalog/${enc(groupId)}/links`,
        { tenant_id: tenantId, role },
        { headers: { ...authHeaders(), 'Idempotency-Key': idempotencyKey } },
      )
      .then((r) => r.data),
  revokeLink: (hubId: string, groupId: string, tenantId: string, expectedVersion: number): Promise<void> =>
    axios
      .post(`${API_BASE}/hubs/${enc(hubId)}/groups/catalog/${enc(groupId)}/links/${enc(tenantId)}/revoke`, { expected_version: expectedVersion }, { headers: authHeaders() })
      .then(() => undefined),
  transferLink: (
    hubId: string,
    groupId: string,
    fromTenantId: string,
    toTenantId: string,
    role: GroupLinkRole,
    expectedVersion: number,
    idempotencyKey: string,
  ): Promise<GroupLink> =>
    axios
      .post<GroupLink>(
        `${API_BASE}/hubs/${enc(hubId)}/groups/catalog/${enc(groupId)}/links/${enc(fromTenantId)}/transfer`,
        { to_tenant_id: toTenantId, role, expected_version: expectedVersion },
        { headers: { ...authHeaders(), 'Idempotency-Key': idempotencyKey } },
      )
      .then((r) => r.data),
  relationships: (hubId: string): Promise<GroupRelationship[]> =>
    axios.get<{ items: GroupRelationship[] }>(`${API_BASE}/hubs/${enc(hubId)}/groups/relationships`, { headers: authHeaders() }).then((r) => r.data.items),
  createRelationship: (
    hubId: string,
    consumerTenantId: string,
    supplierTenantId: string,
    serviceKind: string,
    serviceReference: string,
    idempotencyKey: string,
  ): Promise<GroupRelationship> =>
    axios
      .post<GroupRelationship>(
        `${API_BASE}/hubs/${enc(hubId)}/groups/relationships`,
        { consumer_tenant_id: consumerTenantId, supplier_tenant_id: supplierTenantId, service_kind: serviceKind, service_reference: serviceReference },
        { headers: { ...authHeaders(), 'Idempotency-Key': idempotencyKey } },
      )
      .then((r) => r.data),
  revokeRelationship: (hubId: string, relationshipId: string): Promise<void> =>
    axios.post(`${API_BASE}/hubs/${enc(hubId)}/groups/relationships/${enc(relationshipId)}/revoke`, {}, { headers: authHeaders() }).then(() => undefined),
}

export function describeGroupOrganizerError(err: unknown): string {
  const e = err as { response?: { status?: number; data?: unknown } }
  const status = e?.response?.status
  const body = typeof e?.response?.data === 'string' ? e.response.data.trim() : ''
  switch (status) {
    case 404:
      return 'Você não tem a gestão de grupos deste Hub para este Tenant (ou o registro não existe).'
    case 409:
      return 'Este registro mudou desde que a tela foi carregada. Atualize e tente de novo.'
    case 422:
      return body || 'Os dados informados não foram aceitos.'
    case 400:
      return 'Pedido inválido. Recarregue a tela e tente de novo.'
    default:
      return 'Não foi possível concluir a ação.'
  }
}

// ---- Audit (ADR-0038 §6): who changed what, in the instances of this hub. Hub admins only.

export interface AuditEvent {
  id: string
  at: string
  action: string
  tenant_id?: string
  tenant_name?: string
  actor_id?: string
  actor_email?: string
  actor_name?: string
  /** "hub" when the change was made through the hub's management of an instance. */
  via?: 'hub'
  facts?: Record<string, unknown>
}

export interface AuditPage {
  items: AuditEvent[]
  next?: string
}

export const hubAuditAPI = {
  list: (hubId: string, opts: { tenant?: string; before?: string } = {}): Promise<AuditPage> =>
    axios
      .get<AuditPage>(`${API_BASE}/hubs/${enc(hubId)}/audit`, { headers: authHeaders(), params: { tenant: opts.tenant || undefined, before: opts.before || undefined } })
      .then((r) => r.data),
}

const AUDIT_LABEL: Record<string, string> = {
  'platform.company.created': 'Instância criada',
  'platform.company.status_changed': 'Situação da instância alterada',
  'platform.company.capability_changed': 'Capacidade da instância alterada',
  'platform.company.management_scopes_changed': 'Gestão delegada ao Hub alterada',
  'platform.operator.added': 'Operador de plataforma adicionado',
  'platform.operator.revoked': 'Operador de plataforma retirado',
  'hub.created': 'Hub criado',
  'hub.status_changed': 'Situação do Hub alterada',
  'hub.member.added': 'Agente adicionado ao Hub',
  'hub.member.removed': 'Agente removido do Hub',
  'hub.member.role_changed': 'Papel no Hub alterado',
  'hub.contract.created': 'Contrato criado',
  'hub.contract.status_changed': 'Situação do contrato alterada',
  'hub.grant.granted': 'Acesso concedido',
  'hub.grant.revoked': 'Acesso retirado',
  'hub.grant.manage_changed': 'Chave “Gerenciar” alterada',
  'hub.instance.admin_added': 'Administrador da instância adicionado',
  'hub.instance.admin_removed': 'Administrador da instância retirado',
  'hub.preauthorization.created': 'Autorização por e-mail criada',
  'hub.preauthorization.applied': 'Autorização por e-mail aplicada no primeiro acesso',
  'hub.preauthorization.revoked': 'Autorização por e-mail cancelada',
  'hub.preauthorization.voided': 'Autorização por e-mail anulada',
  'hub.pool.created': 'Equipe criada',
  'hub.pool.updated': 'Equipe alterada',
  'hub.pool.deleted': 'Equipe removida',
  'hub.pool.members_set': 'Integrantes da equipe alterados',
  'hub.pool.instances_set': 'Instâncias da equipe alteradas',
  'channel.connection_created': 'Conexão de canal/integração criada',
  'channel.session_started': 'Sessão de canal iniciada',
  'channel.session_stopped': 'Sessão de canal encerrada',
}

/** A readable sentence for an audit action; an action this screen does not know is shown as it is (never hidden). */
export function auditLabel(action: string): string {
  return AUDIT_LABEL[action] ?? action
}
