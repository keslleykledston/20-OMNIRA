import axios from 'axios'
import { API_BASE } from './config'
import { authHeaders, getTenantId, handleUnauthorized, isUnauthorized } from './session'

// Mirrors internal/retention: how long each kind of data is meant to be kept, a simulation that deletes nothing, legal holds and the guarded erasure of the
// assistant's derived memory. Values are product defaults pending approval of the privacy policy; this is not a statement of LGPD compliance.
export interface RetentionPolicy {
  messages_days: number
  media_days: number
  // true only when an administrator saved a media period on purpose; otherwise media_days is just the displayed default and the media sweep keeps its default window.
  media_days_explicit?: boolean
  copilot_private_days: number
  summaries_days: number
  media_analysis_days: number
  ai_cache_hours: number
  audit_days: number
  enforcement_enabled: boolean
}

export interface RetentionCategory {
  key: string
  class: string
  label: string
  mode: 'report_only' | 'erasable' | 'external'
  note: string
}

// What the existing, automatic media file sweeps really apply to THIS organization (one rule on the server; the simulation uses the same).
export interface RetentionMediaSweep {
  source: 'legacy_60d' | 'policy' // the server's default window, or the organization's own saved period
  effective_days: number
  audio_days?: number // audio files; absent on an older server
  audio_untranscribed_days?: number // audio files without a finished transcript
  why: 'server_switch_off' | 'no_explicit_media_days' | 'explicit_policy'
  legacy_days: number
  from_policy_enabled: boolean // this server lets the sweeps read the organization's policy
  policy_explicit: boolean
  policy_media_days: number
}

export interface RetentionView {
  policy: RetentionPolicy
  configured: boolean
  defaults: RetentionPolicy
  categories: RetentionCategory[]
  server_erasure_enabled: boolean
  media_sweep?: RetentionMediaSweep // absent on an older server
  notice: string
}

export interface RetentionCount {
  past_retention?: number
  eligible?: number
  held?: number
  erasable?: boolean
}

export interface RetentionReport {
  tenant_hold?: boolean
  held_conversations?: number
  messages?: RetentionCount
  media_files?: RetentionCount
  media_analysis?: RetentionCount
  summaries?: RetentionCount
  audit?: RetentionCount
  copilot_private?: {
    eligible_sessions_aged: number
    eligible_sessions_access_revoked: number
    protected_by_pending_proposal: number
    held: number
    eligible_messages: number
    eligible_proposals: number
    erasable: boolean
    sessions_erased?: number
    messages_erased?: number
    proposals_erased?: number
    blocked_by?: string
  }
  refused?: string
}

export interface RetentionRun {
  id: string
  kind: 'simulation' | 'execution'
  status: 'completed' | 'refused' | 'failed'
  report: RetentionReport
  created_at: string
}

export interface RetentionHold {
  id: string
  scope: 'tenant' | 'conversation'
  conversation_id?: string
  reason: string
  created_at: string
  released_at?: string
}

// The word an administrator must send to erase: a click that cannot be made by accident or replayed from a stale page.
export const RETENTION_CONFIRM_WORD = 'ERASE_COPILOT_PRIVATE_MEMORY'

async function call<T>(fn: () => Promise<{ data: T }>): Promise<T> {
  try {
    return (await fn()).data
  } catch (err) {
    if (isUnauthorized(err)) handleUnauthorized()
    throw err
  }
}

const base = () => `${API_BASE}/tenants/${getTenantId()}/retention`

export const retentionAPI = {
  get: () => call<RetentionView>(() => axios.get(base(), { headers: authHeaders() })),
  update: (patch: Partial<RetentionPolicy>) => call<RetentionView>(() => axios.put(base(), patch, { headers: authHeaders() })),
  simulate: () => call<RetentionRun>(() => axios.post(`${base()}/simulate`, {}, { headers: authHeaders() })),
  execute: (confirm: string) => call<RetentionRun>(() => axios.post(`${base()}/execute`, { confirm }, { headers: authHeaders() })),
  runs: () => call<{ runs: RetentionRun[] }>(() => axios.get(`${base()}/runs`, { headers: authHeaders() })),
  holds: () => call<{ holds: RetentionHold[] }>(() => axios.get(`${base()}/holds`, { headers: authHeaders() })),
  createHold: (body: { scope: 'tenant' | 'conversation'; conversation_id?: string; reason: string }) =>
    call<RetentionHold>(() => axios.post(`${base()}/holds`, body, { headers: authHeaders() })),
  releaseHold: (id: string) => call<RetentionHold>(() => axios.post(`${base()}/holds/${id}/release`, {}, { headers: authHeaders() })),
}
