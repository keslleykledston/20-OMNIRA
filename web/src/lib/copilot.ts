import axios from 'axios'
import { API_BASE } from './config'
import { authHeaders, getTenantId, handleUnauthorized, isUnauthorized } from './session'

export type CopilotState = 'ok' | 'disabled' | 'no_budget' | 'unavailable' | 'not_permitted'
export interface CopilotSource { kind: 'message' | 'ticket' | 'summary' | 'topic' | 'media'; ref: string; label: string; consulted_at: string; trust: 'proven' | 'reported' | 'inference' | 'suggestion' | 'unavailable' }
export interface CopilotMessage { id: string; role: 'user' | 'assistant'; text: string; company_id?: string; created_at: string; sources: CopilotSource[]; uncertainty: 'none' | 'partial' | 'insufficient' }
export interface CopilotProposal { id: string; kind: string; state: string; company_id?: string; summary: string; payload: Record<string, unknown>; payload_hash: string; attachments?: Array<{ message_id: string; name: string }>; visibility?: 'private' | 'public' | null; expires_at: string }
export interface CopilotStatus { state: CopilotState; modalities: string[]; video_on_demand: boolean }
export interface CopilotSession { session_id: string; company_id: string; messages: CopilotMessage[]; proposals: CopilotProposal[] }
const base = () => `${API_BASE}/tenants/${getTenantId()}/conversations`
const cfg = () => ({ headers: authHeaders() })
async function call<T>(fn: () => Promise<{ data: T }>): Promise<T> {
  try { return (await fn()).data } catch (err: any) {
    if (isUnauthorized(err)) handleUnauthorized()
    throw Object.assign(new Error(err?.response?.data?.code || 'Copilot indisponível'), { status: err?.response?.status ?? 0, code: err?.response?.data?.code })
  }
}
export const copilotAPI = {
  status: (conversationId: string) => call<CopilotStatus>(() => axios.get(`${base()}/${conversationId}/copilot/status`, cfg())),
  session: (conversationId: string, companyId?: string) => call<CopilotSession>(() => axios.get(`${base()}/${conversationId}/copilot/session`, { ...cfg(), params: companyId ? { company_id: companyId } : undefined })),
  clearSession: (conversationId: string) => call<unknown>(() => axios.delete(`${base()}/${conversationId}/copilot/session`, cfg())),
  send: (conversationId: string, body: { session_id?: string; text: string; company_id?: string; client_request_id: string; attach_message_ids?: string[] }) =>
    call<{ message: CopilotMessage; proposals: CopilotProposal[]; state: 'ok' }>(() => axios.post(`${base()}/${conversationId}/copilot/messages`, body, cfg())),
  edit: (conversationId: string, proposalId: string, payload: Record<string, unknown>, companyId?: string) =>
    call<{ proposal: CopilotProposal }>(() => axios.post(`${base()}/${conversationId}/copilot/proposals/${proposalId}/edit`, { payload }, { ...cfg(), params: companyId ? { company_id: companyId } : undefined })).then((r) => r.proposal),
  confirm: (conversationId: string, proposalId: string, payloadHash: string, clientRequestId: string, companyId?: string) =>
    call<{ proposal: CopilotProposal }>(() => axios.post(`${base()}/${conversationId}/copilot/proposals/${proposalId}/confirm`, { payload_hash: payloadHash, client_request_id: clientRequestId, company_id: companyId ?? '' }, cfg())).then((r) => r.proposal),
  // 204: the caller marks the proposal cancelled locally
  cancel: (conversationId: string, proposalId: string, companyId?: string) =>
    call<unknown>(() => axios.post(`${base()}/${conversationId}/copilot/proposals/${proposalId}/cancel`, {}, { ...cfg(), params: companyId ? { company_id: companyId } : undefined })),
}
