import axios from 'axios'
import { API_BASE } from './config'
import { queryClient } from './queryClient'

// The operation a TAB works in (tenant + acting hub) is per tab: sessionStorage is the authority, localStorage only seeds a NEW tab with the
// last choice. Before this, every tab read one global localStorage value at request time, so switching in tab A silently changed the next
// request of tab B. The values grant nothing: every request is authorized again by the server and RLS.

function session(): Storage | null {
  try {
    return window.sessionStorage
  } catch {
    return null
  }
}
function local(): Storage | null {
  try {
    return window.localStorage
  } catch {
    return null
  }
}

/** The tab's value, or the seed (last choice in any tab) while the tab has not been pinned. */
export function ctxGet(key: string): string {
  try {
    const own = session()?.getItem(key)
    if (own !== null && own !== undefined) return own
    return local()?.getItem(key) ?? ''
  } catch {
    return ''
  }
}

/** Called once when the app boots in a tab: from then on the tab keeps its own values whatever other tabs choose. */
export function pinTabContext(keys: string[]): void {
  for (const k of keys) {
    try {
      if (session()?.getItem(k) === null) {
        // absence is pinned too: a tab that is not acting for a hub must not start acting because another tab did
        session()?.setItem(k, local()?.getItem(k) ?? '')
      }
    } catch {
      // storage blocked: the tab reads the seed
    }
  }
}

/** Sets the tab's value and the seed for tabs opened later. */
export function ctxSet(key: string, value: string): void {
  try {
    session()?.setItem(key, value)
    local()?.setItem(key, value)
  } catch {
    // storage blocked: the tab keeps what it had
  }
}

/** Clears the tab's value (an explicit empty one: it must not fall back to another tab's seed) and the seed. */
export function ctxRemove(key: string): void {
  try {
    session()?.setItem(key, '')
    local()?.removeItem(key)
  } catch {
    // nothing to clear
  }
}

/** Forgets the tab's values entirely (sign-out). */
export function ctxForget(keys: string[]): void {
  for (const k of keys) {
    try {
      session()?.removeItem(k)
      local()?.removeItem(k)
    } catch {
      // nothing to clear
    }
  }
}

// ---- switching operations without reloading the page -------------------------------------------------------------------------------------

let softSwitch = false
let navigator: ((path: string) => void) | null = null
let epoch = 0
const listeners = new Set<() => void>()

/** Switching without a reload is on only where the server mounted the Workspace operations route (OMNIRA_WORKSPACE_OPS_ENABLED). */
export async function probeWorkspaceOperations(): Promise<boolean> {
  try {
    const r = await axios.get(`${API_BASE}/me/operations`, { validateStatus: () => true })
    softSwitch = r.status === 200
  } catch {
    softSwitch = false
  }
  return softSwitch
}

export const softSwitchEnabled = (): boolean => softSwitch
/** Test seam. */
export function setSoftSwitch(on: boolean): void {
  softSwitch = on
}

export function registerNavigator(fn: ((path: string) => void) | null): void {
  navigator = fn
}

export function subscribeEpoch(fn: () => void): () => void {
  listeners.add(fn)
  return () => listeners.delete(fn)
}
export const getEpoch = (): number => epoch

/**
 * Goes to `path` in the operation the storage now names. With soft switching on: requests in flight are cancelled, the whole client cache is
 * dropped (its keys do not carry the acting dimension), and the route tree remounts (epoch) so every component, stream and hook starts again
 * in the new operation; no page reload. Otherwise a full navigation, as before.
 */
export function goToContext(path: string): void {
  if (!softSwitch || !navigator) {
    window.location.assign(path)
    return
  }
  void queryClient.cancelQueries()
  queryClient.clear()
  epoch += 1
  listeners.forEach((fn) => fn())
  navigator(path)
}
