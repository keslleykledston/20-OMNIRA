import axios from 'axios'
import { API_BASE } from './config'
import { authHeaders } from './session'

// /platform/operator-status (ADR-0038): whether the signed-in person is a platform operator, on
// its own — independent of every OTHER platform feature's own flag (Update Manager, the SLA alert
// kill switch, Context Intelligence v2...). usePlatformOperator() is the ONLY caller; nothing else
// should probe operator status through a feature-specific endpoint (found 2026-11-15: doing so
// through Update Manager's /platform/installation denied a real operator the whole admin console
// on a host where Update Manager alone happened to be disabled).
export interface PlatformOperatorStatus {
  is_operator: boolean
}

export const platformOperatorAPI = {
  get: (): Promise<PlatformOperatorStatus> =>
    axios.get<PlatformOperatorStatus>(`${API_BASE}/platform/operator-status`, { headers: authHeaders() }).then((r) => r.data),
}

// /platform/people/{deactivate,reactivate} (ADR-0038): take a person out of the whole platform (users.status, every session and app,
// the Keycloak account) or back in. Only a platform operator gets past the server; memberships are kept.
export interface PlatformPersonStatus {
  user_id: string
  email: string
  status: 'active' | 'inactive'
  sessions_revoked: number
  devices_revoked: number
  /** disabled | enabled | unchanged | failed (do it in Keycloak) | not_configured (OMNIRA does not manage the Keycloak accounts) */
  sign_in: 'disabled' | 'enabled' | 'unchanged' | 'failed' | 'not_configured'
}

export const platformPeopleAPI = {
  setActive: (email: string, active: boolean): Promise<PlatformPersonStatus> =>
    axios
      .post<PlatformPersonStatus>(`${API_BASE}/platform/people/${active ? 'reactivate' : 'deactivate'}`, { email }, { headers: authHeaders() })
      .then((r) => r.data),
}
