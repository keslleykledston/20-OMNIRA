import axios from 'axios';
import { useQuery } from '@tanstack/react-query';
import { API_BASE } from './config';
import { authHeaders, getTenantId, handleUnauthorized, isUnauthorized } from './session';
import type { FollowupResponse } from './ticketFollowup';

// Group operations F6 (ADR-0062 "Central ERP do grupo"): the ERP tickets of the group's company, linking an existing one to a subject and commenting on it with
// evidence. Everything here is a client of the server: the company is resolved there (never sent), what is allowed comes from `capabilities`, and a write only leaves
// with the confirmation token of a preview. With the company's `group_erp_central` switch off the capabilities answer is "everything disabled" and nothing is shown.

export type ErpCapabilityKey = 'list' | 'detail' | 'create' | 'link_existing' | 'comment' | 'attach' | 'edit_status' | 'edit_fields' | 'open_in_erp';
export type ErpReason =
  | 'entitlement_off' | 'no_permission' | 'no_integration' | 'credential_invalid' | 'no_company' | 'company_ambiguous' | 'not_supported_by_adapter' | 'not_configured' | 'hub_status_disabled';
export interface ErpCapability { enabled: boolean; reason?: ErpReason | string }
export type ErpScope = 'company' | 'group' | 'subject';

export interface GroupErpCapabilities {
  enabled: boolean;
  company: { state: 'resolved' | 'unresolved'; reason?: string };
  capabilities: Partial<Record<ErpCapabilityKey, ErpCapability>>;
  list_scopes: Partial<Record<ErpScope, ErpCapability>>;
}

export interface ErpTicketRow {
  external_id: string;
  title: string;
  status_code: string;
  status_label: string;
  assignee?: string | null;
  updated_at?: string | null;
  linked: boolean;
  linked_elsewhere: boolean;
  service_case_id?: string;
  opened_by_name?: string;
  /** F8/B3: the ERP's own page of the ticket; null when it cannot be built (and always null in scope=group|subject). Only an http(s) address is ever linked. */
  crm_url?: string | null;
}

export interface ErpTicketPage {
  scope: ErpScope;
  state: 'ok' | 'not_configured' | 'credential_invalid' | 'crm_unavailable';
  items: ErpTicketRow[];
  next_cursor?: string;
  has_more: boolean;
  total: number;
  last_synced_at?: string | null;
  cached: boolean;
}

export interface ErpPreview {
  action: 'followup';
  destination: { company_id?: string; provider?: string; external_ticket_id?: string; status_label?: string; service_case_id?: string };
  comment: { content: string; chars: number; private: boolean; visibility: 'internal' | 'public'; author?: { user_id?: string; name?: string } };
  messages: { message_id: string; direction: string; kind: string; created_at: string; text_chars: number; is_evidence?: boolean }[];
  files: { message_id: string; name: string; mime: string; size_bytes: number }[];
  total_file_bytes: number;
  confirmation_token: string;
  expires_at: string;
}

/** The payload of the preview AND of the send: they must be identical, so it is one object built once. */
export interface ErpWrite {
  service_case_id: string;
  /** F8/B3: the demand under the name the group screen uses; sent (equal to service_case_id) only when the dialog starts from a subject. */
  subject_id?: string;
  /** F8/B3: the SERVER adds the demand's own non-private evidence messages (the client never lists them; the preview shows them). Sent only when true. */
  include_subject_evidence?: boolean;
  content: string;
  private: boolean;
  message_ids: string[];
  attachment_ids: string[];
}

export const erpCapsKey = (tenantId: string, conversationId: string) => ['group-erp-capabilities', tenantId, conversationId] as const;
export const erpTicketsKey = (tenantId: string, conversationId: string, scope: ErpScope, subjectId: string, status: string) =>
  ['group-erp-tickets', tenantId, conversationId, scope, subjectId, status] as const;

const base = (conversationId: string) => `${API_BASE}/tenants/${getTenantId()}/inbox/conversations/${conversationId}`;

async function call<T>(run: () => Promise<{ data: T }>): Promise<T> {
  try {
    return (await run()).data;
  } catch (err) {
    if (isUnauthorized(err)) handleUnauthorized();
    throw err;
  }
}

export const groupErpAPI = {
  capabilities: (conversationId: string, signal?: AbortSignal) =>
    call<GroupErpCapabilities>(() => axios.get(`${base(conversationId)}/erp/capabilities`, { headers: authHeaders(), signal })),

  tickets: (conversationId: string, p: { scope: ErpScope; subjectId?: string; status?: string; cursor?: string; pageSize?: number }, signal?: AbortSignal) =>
    call<ErpTicketPage>(() =>
      axios.get(`${base(conversationId)}/erp/tickets`, {
        params: { scope: p.scope, status: p.status ?? 'open', page_size: p.pageSize ?? 20, ...(p.scope === 'subject' && p.subjectId ? { subject_id: p.subjectId } : {}), ...(p.cursor ? { cursor: p.cursor } : {}) },
        headers: authHeaders(),
        signal,
      }),
    ),

  /** The company is read on the server; the id only names the ticket. Nothing but `external_ticket_id` is accepted. */
  link: (conversationId: string, caseId: string, externalTicketId: string) =>
    call<{ linked: boolean; replayed: boolean }>(() => axios.post(`${base(conversationId)}/subjects/${caseId}/erp-ticket/link`, { external_ticket_id: externalTicketId }, { headers: authHeaders() })),

  preview: (conversationId: string, body: ErpWrite) => call<ErpPreview>(() => axios.post(`${base(conversationId)}/erp/preview`, body, { headers: authHeaders() })),
};

export type ConfirmationCode = 'confirmation_mismatch' | 'confirmation_expired' | 'confirmation_already_used' | 'confirmation_invalid' | 'confirmation_required';

export type ErpSendResult =
  | { kind: 'sent'; data: FollowupResponse }
  | { kind: 'uncertain'; attemptId?: string; data?: FollowupResponse } // the ERP may have it: never sent again, only checked
  | { kind: 'rejected'; data?: FollowupResponse }
  | { kind: 'confirmation'; code: ConfirmationCode }
  | { kind: 'refused'; messageId?: string; reason?: string }
  | { kind: 'in_progress' }
  | { kind: 'duplicate' }
  | { kind: 'company_unresolved' }
  | { kind: 'forbidden' }
  | { kind: 'error' };

const CONFIRMATION_CODES = ['confirmation_mismatch', 'confirmation_expired', 'confirmation_already_used', 'confirmation_invalid', 'confirmation_required'] as const;

/** One request per confirmation. An answer that may have reached the ERP (timeout, 5xx, no answer) is UNCERTAIN, never "failed": it is never repeated blind. */
export async function sendErpFollowup(conversationId: string, body: ErpWrite, confirmationToken: string, idempotencyKey: string): Promise<ErpSendResult> {
  try {
    const res = await axios.post(
      `${base(conversationId)}/erp/followup`,
      { ...body, confirmation_token: confirmationToken },
      { headers: { ...authHeaders(), 'Idempotency-Key': idempotencyKey, 'Content-Type': 'application/json' } },
    );
    return { kind: 'sent', data: res.data };
  } catch (err) {
    if (isUnauthorized(err)) {
      handleUnauthorized();
      return { kind: 'forbidden' };
    }
    const e = err as { response?: { status?: number; data?: { code?: string; attempt_id?: string; reason?: string; message_id?: string; files?: unknown } } };
    const status = e.response?.status;
    const data = e.response?.data;
    const code = typeof data === 'object' && data ? data.code : undefined;
    if (!e.response || (status && status >= 500 && status !== 503)) return { kind: 'uncertain' };
    if (code && (CONFIRMATION_CODES as readonly string[]).includes(code)) return { kind: 'confirmation', code: code as ConfirmationCode };
    if (code === 'write_outcome_uncertain' || code === 'NOTE_OUTCOME_UNCERTAIN') return { kind: 'uncertain', attemptId: data?.attempt_id, data: data?.files ? (data as unknown as FollowupResponse) : undefined };
    if (code === 'NOTE_IN_PROGRESS') return { kind: 'in_progress' };
    if (code === 'NOTE_DUPLICATE') return { kind: 'duplicate' };
    if (code === 'erp_company_unresolved') return { kind: 'company_unresolved' };
    if (status === 403) return { kind: 'forbidden' };
    if (status === 422 && code === 'ATTACHMENT_REFUSED') return { kind: 'refused', messageId: data?.message_id, reason: data?.reason };
    if (status === 422) return { kind: 'rejected', data: data?.files ? (data as unknown as FollowupResponse) : undefined };
    return { kind: 'error' };
  }
}

export type PreviewFailure = 'refused' | 'company_unresolved' | 'not_linked' | 'not_supported' | 'forbidden' | 'error';
export function previewFailure(err: unknown): { kind: PreviewFailure; messageId?: string; reason?: string } {
  const e = err as { response?: { status?: number; data?: { code?: string; message_id?: string; reason?: string } } } | null;
  const status = e?.response?.status;
  const code = e?.response?.data?.code;
  if (status === 422 && code === 'ATTACHMENT_REFUSED') return { kind: 'refused', messageId: e?.response?.data?.message_id, reason: e?.response?.data?.reason };
  if (code === 'erp_company_unresolved') return { kind: 'company_unresolved' };
  if (code === 'TICKET_NOT_LINKED') return { kind: 'not_linked' };
  if (code === 'NOTE_NOT_SUPPORTED' || code === 'ATTACHMENTS_NOT_SUPPORTED') return { kind: 'not_supported' };
  if (status === 403) return { kind: 'forbidden' };
  return { kind: 'error' };
}

/** `erp_company_unresolved` arrives as 409 or 422 with the code in the body: the conversation is not affected, only the ERP section says so. */
export function isCompanyUnresolved(err: unknown): boolean {
  const e = err as { response?: { status?: number; data?: { code?: string } } } | null;
  return e?.response?.data?.code === 'erp_company_unresolved';
}

// ---- wording (pt-BR). Reasons are stable codes from the server; the words live here. ----

export const REASON_TEXT: Record<string, string> = {
  entitlement_off: 'Recurso não liberado para esta empresa.',
  no_permission: 'Você não tem permissão para esta ação.',
  no_integration: 'Esta empresa ainda não tem integração com o ERP.',
  credential_invalid: 'A credencial da integração com o ERP precisa ser revisada.',
  no_company: 'Este grupo não está vinculado a uma empresa.',
  company_ambiguous: 'O grupo tem mais de uma empresa possível: o vínculo precisa ser único.',
  not_supported_by_adapter: 'O ERP desta empresa não oferece esta ação.',
  not_configured: 'A integração com o ERP ainda não foi configurada.',
  hub_status_disabled: 'Desativado para o acesso pelo Hub.',
};
export const reasonText = (reason?: string): string => (reason ? REASON_TEXT[reason] ?? 'Indisponível no momento.' : 'Indisponível no momento.');

export const CAPABILITY_LABEL: Record<ErpCapabilityKey, string> = {
  list: 'Consultar chamados', detail: 'Ver detalhes', create: 'Criar chamado', link_existing: 'Vincular chamado existente', comment: 'Comentar no chamado',
  attach: 'Anexar arquivos', edit_status: 'Alterar a situação', edit_fields: 'Editar campos', open_in_erp: 'Abrir no ERP',
};
export const SCOPE_LABEL: Record<ErpScope, string> = { company: 'Empresa', group: 'Este grupo', subject: 'Assunto' };

/** True when the section is worth showing: the switch is on, or something is enabled. Everything off for `entitlement_off` is "the feature does not exist here". */
export function erpVisible(c: GroupErpCapabilities | undefined | null): boolean {
  if (!c || typeof c !== 'object' || !c.capabilities) return false;
  if (c.enabled === true) return true;
  return Object.values(c.capabilities).some((x) => x?.enabled);
}

export const capOn = (c: GroupErpCapabilities | undefined | null, k: ErpCapabilityKey): boolean => !!c?.capabilities?.[k]?.enabled;
export const capReason = (c: GroupErpCapabilities | undefined | null, k: ErpCapabilityKey): string => reasonText(c?.capabilities?.[k]?.reason);

/** What the capabilities say is NOT available, with the reason in words (never a button that fails). */
export function unavailableActions(c: GroupErpCapabilities): { key: ErpCapabilityKey; label: string; reason: string }[] {
  return (Object.keys(CAPABILITY_LABEL) as ErpCapabilityKey[])
    .filter((k) => c.capabilities[k] && !c.capabilities[k]!.enabled)
    .map((k) => ({ key: k, label: CAPABILITY_LABEL[k], reason: reasonText(c.capabilities[k]!.reason) }));
}

export function syncedAgo(iso: string | null | undefined, now: number = Date.now()): string {
  if (!iso) return 'sem data de atualização';
  const t = new Date(iso).getTime();
  if (Number.isNaN(t)) return 'sem data de atualização';
  const min = Math.max(0, Math.floor((now - t) / 60_000));
  if (min < 1) return 'Atualizado agora há pouco';
  if (min < 60) return `Atualizado há ${min} min`;
  const h = Math.floor(min / 60);
  if (h < 24) return `Atualizado há ${h} h`;
  return `Atualizado há ${Math.floor(h / 24)} d`;
}
export const STALE_AFTER_MS = 15 * 60_000;
export const isStale = (iso: string | null | undefined, now: number = Date.now()): boolean => {
  if (!iso) return true;
  const t = new Date(iso).getTime();
  return Number.isNaN(t) || now - t > STALE_AFTER_MS;
};

export function safeErpUrl(url?: string | null): string | null {
  if (!url) return null;
  try {
    const u = new URL(url);
    return u.protocol === 'https:' || u.protocol === 'http:' ? u.toString() : null;
  } catch {
    return null;
  }
}

export function describeLinkError(err: unknown): string {
  const e = err as { response?: { status?: number; data?: { code?: string } } } | null;
  const code = e?.response?.data?.code;
  if (code === 'ticket_already_linked') return 'Este chamado já está vinculado a outro assunto.';
  if (code === 'case_already_has_ticket') return 'Este assunto já tem outro chamado vinculado.';
  if (code === 'erp_company_unresolved') return 'O grupo não tem uma empresa única vinculada ao ERP.';
  if (e?.response?.status === 404) return 'Não foi possível vincular este chamado a este assunto.';
  if (e?.response?.status === 403) return 'Você não tem permissão para vincular chamados.';
  if (e?.response?.status === 503) return 'O ERP não respondeu. Nada foi alterado; tente de novo.';
  return 'Não foi possível vincular o chamado. Nada foi alterado.';
}

/** Shared read of the capabilities. 403/404/409 or an unknown shape = the feature is not here (no section). */
export function useGroupErpCapabilities(conversationId: string, enabled: boolean) {
  const tenantId = getTenantId();
  const q = useQuery({
    queryKey: erpCapsKey(tenantId, conversationId),
    queryFn: ({ signal }) => groupErpAPI.capabilities(conversationId, signal),
    enabled: enabled && !!conversationId,
    retry: false,
    staleTime: 30_000,
    refetchOnWindowFocus: false,
  });
  const caps = q.isError ? undefined : q.data;
  return { ...q, caps, visible: erpVisible(caps) };
}
