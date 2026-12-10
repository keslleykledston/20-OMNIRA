import axios from 'axios'
import { handleUnauthorized, isUnauthorized } from './session'
import { scopedHeaders, tenantBase, type DelegatedTarget } from './acting'

export type CopilotState = 'ok' | 'disabled' | 'no_budget' | 'unavailable' | 'not_permitted'
export interface CopilotSource { kind: 'message' | 'ticket' | 'summary' | 'topic' | 'media'; ref: string; label: string; consulted_at: string; trust: 'proven' | 'reported' | 'inference' | 'suggestion' | 'unavailable' }
export type CopilotTicketBlock = { external_id: string; number: string; title: string; status_label: string; company?: string }
export type CopilotBlock =
  | { type: 'summary'; title?: string; text: string }
  | ({ type: 'ticket' } & CopilotTicketBlock)
  | { type: 'ticket_list'; items: CopilotTicketBlock[] }
  | { type: 'evidence'; label: string; quote?: string; source: { kind: 'message' | 'ticket' | 'media' | 'summary'; ref: string }; trust: string }
  | { type: 'pending'; text: string; status: string }
  | { type: 'suggestion'; text: string; purpose?: string }
  | { type: 'media_analysis'; media_id?: string; kind: 'image' | 'audio' | 'document' | 'video'; summary: string; transcript?: string; uncertainty: string }
export interface CopilotMessage { id: string; role: 'user' | 'assistant'; text: string; company_id?: string; created_at: string; sources: CopilotSource[]; uncertainty: 'none' | 'partial' | 'insufficient'; blocks?: CopilotBlock[] }
export interface CopilotProposal { id: string; kind: string; state: string; error?: string; code?: string; error_code?: string; company_id?: string; summary: string; payload: Record<string, unknown>; payload_hash: string; attachments?: Array<{ message_id: string; name: string }>; visibility?: 'private' | 'public' | null; expires_at: string }
export interface CopilotStatus { state: CopilotState; modalities: string[]; video_on_demand: boolean }
export interface CopilotSession { session_id: string; company_id: string; messages: CopilotMessage[]; proposals: CopilotProposal[] }

/** Browser opt-ins (a localStorage key or a build-time variable); absent = the panel/Details that existed before. Display switches only: they authorize nothing. */
export const copilotPanelFlag = (): boolean => localStorage.getItem('omnira.copilot.panel') === '1' || import.meta.env.VITE_COPILOT_PANEL === '1'
export const copilotDelegatedFlag = (): boolean => localStorage.getItem('omnira.copilot.delegated') === '1' || import.meta.env.VITE_COPILOT_DELEGATED === '1'

// Every call may name the instance and the Hub it works on (the Hub's own inbox, where the session's tenant is another company): `target` puts that company in the URL and
// the Hub in the acting header. Without it nothing changes (the session's own tenant; inside an instance entered as a Hub agent the global interceptor adds the header).
// The header grants nothing: the server proves hub -> contract -> grant -> `copilot.use` (and the conversation's visibility) on every request.
const base = (target?: DelegatedTarget) => `${tenantBase(target)}/conversations`
const cfg = (target?: DelegatedTarget, extra: Record<string, unknown> = {}) => ({ headers: scopedHeaders(target), ...extra })
const company = (companyId?: string) => (companyId ? { company_id: companyId } : undefined)
async function call<T>(fn: () => Promise<{ data: T }>): Promise<T> {
  try { return (await fn()).data } catch (err: any) {
    if (isUnauthorized(err)) handleUnauthorized()
    throw Object.assign(new Error(err?.response?.data?.code || 'Copilot indisponível'), { status: err?.response?.status ?? 0, code: err?.response?.data?.code })
  }
}
export const copilotAPI = {
  status: (conversationId: string, target?: DelegatedTarget) => call<CopilotStatus>(() => axios.get(`${base(target)}/${conversationId}/copilot/status`, cfg(target))),
  session: (conversationId: string, companyId?: string, target?: DelegatedTarget) => call<CopilotSession>(() => axios.get(`${base(target)}/${conversationId}/copilot/session`, cfg(target, { params: company(companyId) }))),
  clearSession: (conversationId: string, target?: DelegatedTarget) => call<unknown>(() => axios.delete(`${base(target)}/${conversationId}/copilot/session`, cfg(target))),
  send: (conversationId: string, body: { session_id?: string; text: string; company_id?: string; client_request_id: string; attach_message_ids?: string[]; focus_message_ids?: string[] }, target?: DelegatedTarget, signal?: AbortSignal) =>
    // `signal`: aborting it cancels the request, and the server then cancels the question's own calls (model, CRM reads) on ITS side. It says nothing about what the provider does with a call it already received.
    call<{ message: CopilotMessage; proposals: CopilotProposal[]; state: 'ok' }>(() => axios.post(`${base(target)}/${conversationId}/copilot/messages`, body, cfg(target, signal ? { signal } : {}))),
  edit: (conversationId: string, proposalId: string, payload: Record<string, unknown>, companyId?: string, target?: DelegatedTarget) =>
    call<{ proposal: CopilotProposal }>(() => axios.post(`${base(target)}/${conversationId}/copilot/proposals/${proposalId}/edit`, { payload }, cfg(target, { params: company(companyId) }))).then((r) => r.proposal),
  confirm: (conversationId: string, proposalId: string, payloadHash: string, clientRequestId: string, companyId?: string, target?: DelegatedTarget) =>
    call<{ proposal: CopilotProposal }>(() => axios.post(`${base(target)}/${conversationId}/copilot/proposals/${proposalId}/confirm`, { payload_hash: payloadHash, client_request_id: clientRequestId, company_id: companyId ?? '' }, cfg(target))).then((r) => r.proposal),
  // 204: the caller marks the proposal cancelled locally
  cancel: (conversationId: string, proposalId: string, companyId?: string, target?: DelegatedTarget) =>
    call<unknown>(() => axios.post(`${base(target)}/${conversationId}/copilot/proposals/${proposalId}/cancel`, {}, cfg(target, { params: company(companyId) }))),
}
