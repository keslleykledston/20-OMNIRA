import axios from 'axios'
import { handleUnauthorized, isUnauthorized } from './session'
import { scopedHeaders, tenantBase, type DelegatedTarget } from './acting'

export type CrmTicketState = 'ok' | 'crm_unavailable' | 'credential_invalid' | 'unauthorized' | 'not_configured'
export interface CrmTicketSummary {
  external_id: string; number: string; title: string; status_code: string; status_label: string
  assignee: string | null; updated_at: string | null; linked: boolean; active: boolean
}
export interface CrmTicketList {
  state: CrmTicketState; company: { id: string; name: string }; items: CrmTicketSummary[]
  page: number; page_size: number; has_more: boolean; total: number; q_scope: 'page'; fetched_at: string; stale: boolean
}
export interface CrmTicketDetail {
  state: CrmTicketState
  ticket: CrmTicketSummary & { company: { id: string; name: string }; description: string; created_at: string; crm_url: string | null }
  timeline: Array<{ id: string; event_id: string; type: string; author: string; date: string; content: string; is_private: boolean; attachments: Array<{ id: string; name: string; mime: string; size: number }> }>
  capabilities: { add_note: boolean; add_followup: boolean; attach: boolean; change_status: boolean; link: boolean }
  fetched_at: string
}
// `target` names the instance and the Hub the ticket browser works on (the Hub's own inbox); without it, the session's tenant exactly as before.
const base = (target?: DelegatedTarget) => `${tenantBase(target)}/conversations`
const cfg = (target?: DelegatedTarget) => ({ headers: scopedHeaders(target) })
async function call<T>(fn: () => Promise<{ data: T }>): Promise<T> {
  try { return (await fn()).data } catch (err: any) {
    if (isUnauthorized(err)) handleUnauthorized()
    const status = err?.response?.status ?? 0
    const code = err?.response?.data?.code
    if (status === 401 || status === 403 || status === 404 || status === 409 || status === 429 || status === 503) {
      throw Object.assign(new Error(code || `CRM request failed (${status})`), { status, code })
    }
    throw Object.assign(new Error('CRM indisponível'), { status })
  }
}
export const crmTicketsAPI = {
  list: (conversationId: string, params: { company_id?: string; scope?: 'active' | 'history' | 'all'; page?: number; page_size?: number; q?: string }, target?: DelegatedTarget) =>
    call<CrmTicketList>(() => axios.get(`${base(target)}/${conversationId}/crm/tickets`, { ...cfg(target), params })),
  detail: (conversationId: string, externalId: string, companyId?: string, target?: DelegatedTarget) =>
    call<CrmTicketDetail>(() => axios.get(`${base(target)}/${conversationId}/crm/tickets/${encodeURIComponent(externalId)}`, { ...cfg(target), params: companyId ? { company_id: companyId } : undefined })),
  link: (conversationId: string, externalId: string, clientRequestId: string, target?: DelegatedTarget) =>
    call<unknown>(() => axios.post(`${base(target)}/${conversationId}/crm/tickets/${encodeURIComponent(externalId)}/link`, { client_request_id: clientRequestId }, cfg(target))),
}
