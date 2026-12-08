import axios from 'axios'
import { API_BASE } from './config'
import { authHeaders, getTenantId } from './session'
import { ctxGet, ctxRemove, ctxSet } from './workspaceContext'

// Delegated serving (ADR-0040). A person who attends an instance only through the Hub works in the SAME workspace as its members, but
// every request for that instance declares the context it acts in: `X-Omnira-Acting-As: hub:<id>`. The header grants nothing; the server proves
// hub -> contract -> grant -> permissions on its own for each request. It is added ONLY to requests for the instance the session is acting in.
export const ACTING_KEY = 'actingHub'
export const ACTING_NAME_KEY = 'actingName'
export const ACTING_HEADER = 'X-Omnira-Acting-As'

// per tab (lib/workspaceContext.ts): one tab acting for a hub never makes another tab act for it
const read = (key: string): string => ctxGet(key)

export const getActingHub = (): string => read(ACTING_KEY)
export const getActingName = (): string => read(ACTING_NAME_KEY)
export const isActing = (): boolean => !!read(ACTING_KEY)

export function setActing(hubId: string, instanceName: string): void {
  ctxSet(ACTING_KEY, hubId)
  ctxSet(ACTING_NAME_KEY, instanceName)
}

export function clearActing(): void {
  ctxRemove(ACTING_KEY)
  ctxRemove(ACTING_NAME_KEY)
}

/** Where an <img>/<audio>/<video> loads a message's file from. They cannot send the acting header, so the delegated path names the hub in the URL. */
export function messageMediaUrl(tenantId: string, messageId: string): string {
  const hub = getActingHub()
  return hub
    ? `/api/v1/hubs/${hub}/serve/${tenantId}/messages/${messageId}/media`
    : `/api/v1/tenants/${tenantId}/messages/${messageId}/media`
}

/** The instance a conversation of the Hub's unified inbox belongs to, and the Hub it is served through. */
export interface DelegatedTarget {
  tenantId: string
  hubId: string
}

/** `/tenants/{id}` of the instance a panel works on: the target's company when given (the Hub's unified inbox), otherwise the session's own. */
export const tenantBase = (target?: DelegatedTarget): string => `${API_BASE}/tenants/${target?.tenantId ?? getTenantId()}`

/**
 * Headers of a request for the instance a panel works on. In the Hub's unified inbox the session's own tenant is another one, so the request names the instance in
 * its URL and the Hub in the acting header itself (the global interceptor only adds it for the session's tenant). The header grants nothing: the server proves
 * hub -> contract -> grant -> key on every request.
 */
export const scopedHeaders = (target?: DelegatedTarget, extra: Record<string, string> = {}): Record<string, string> => ({
  ...authHeaders(),
  ...(target ? { [ACTING_HEADER]: `hub:${target.hubId}` } : {}),
  ...extra,
})

let installed = false

/** Adds the acting header to the requests for the instance the session is acting in. Idempotent (hot reload safe). */
export function installActingInterceptor(): void {
  if (installed) return
  installed = true
  axios.interceptors.request.use((config) => {
    if (config.headers.has(ACTING_HEADER)) return config
    const hub = getActingHub()
    if (!hub) return config
    const tenant = getTenantId()
    const url = String(config.url ?? '')
    if (tenant && url.includes(`/tenants/${tenant}/`)) {
      config.headers.set(ACTING_HEADER, `hub:${hub}`)
    }
    return config
  })
}
