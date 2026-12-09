import axios from 'axios'
import { API_BASE } from './config'
import { authHeaders, getTenantId, handleUnauthorized, isUnauthorized } from './session'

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
const base = () => `${API_BASE}/tenants/${getTenantId()}/conversations`
const cfg = () => ({ headers: authHeaders() })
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
  list: (conversationId: string, params: { company_id?: string; scope?: 'active' | 'history' | 'all'; page?: number; page_size?: number; q?: string }) =>
    call<CrmTicketList>(() => axios.get(`${base()}/${conversationId}/crm/tickets`, { ...cfg(), params })),
  detail: (conversationId: string, externalId: string, companyId?: string) =>
    call<CrmTicketDetail>(() => axios.get(`${base()}/${conversationId}/crm/tickets/${encodeURIComponent(externalId)}`, { ...cfg(), params: companyId ? { company_id: companyId } : undefined })),
  link: (conversationId: string, externalId: string, clientRequestId: string) =>
    call<unknown>(() => axios.post(`${base()}/${conversationId}/crm/tickets/${encodeURIComponent(externalId)}/link`, { client_request_id: clientRequestId }, cfg())),
}
