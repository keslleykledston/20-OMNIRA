import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { getTenantId, TENANT_KEY } from '../lib/session'
import { ACTING_KEY, ACTING_NAME_KEY, getActingHub } from '../lib/acting'
import { enterDelegatedInstance, switchTenant } from '../lib/tenants'
import { queryClient } from '../lib/queryClient'
import { getEpoch, goToContext, pinTabContext, registerNavigator, setSoftSwitch, subscribeEpoch } from '../lib/workspaceContext'

const A = 'aaaaaaaa-0000-0000-0000-00000000000a'
const B = 'bbbbbbbb-0000-0000-0000-00000000000b'
const HUB = 'hhhhhhhh-0000-0000-0000-0000000000hh'
const KEYS = [TENANT_KEY, ACTING_KEY, ACTING_NAME_KEY]

// Simulates "another tab": same localStorage, a sessionStorage of its own.
function otherTab(fn: () => void): void {
  const mine = { ...window.sessionStorage }
  window.sessionStorage.clear()
  pinTabContext(KEYS)
  fn()
  window.sessionStorage.clear()
  for (const [k, v] of Object.entries(mine)) window.sessionStorage.setItem(k, v as string)
}

describe('operation per tab', () => {
  beforeEach(() => {
    localStorage.clear()
    setSoftSwitch(false)
    registerNavigator(null)
  })
  afterEach(() => {
    vi.restoreAllMocks()
  })

  it('a new tab starts from the last choice made in any tab', () => {
    localStorage.setItem(TENANT_KEY, A)
    pinTabContext(KEYS)
    expect(getTenantId()).toBe(A)
    expect(getActingHub()).toBe('')
  })

  it('switching in another tab does not change this tab (tenant nor acting hub)', () => {
    localStorage.setItem(TENANT_KEY, A)
    pinTabContext(KEYS)
    otherTab(() => enterDelegatedInstance(B, HUB, 'B', () => undefined))
    // this tab: still its own tenant, and NOT acting for the hub the other tab entered
    expect(getTenantId()).toBe(A)
    expect(getActingHub()).toBe('')
    // the other tab's choice seeds tabs opened later
    expect(localStorage.getItem(TENANT_KEY)).toBe(B)
    expect(localStorage.getItem(ACTING_KEY)).toBe(HUB)
  })

  it('leaving the hub in this tab keeps an explicit "not acting", never the seed of another tab', () => {
    localStorage.setItem(TENANT_KEY, A)
    pinTabContext(KEYS)
    enterDelegatedInstance(B, HUB, 'B', () => undefined)
    expect(getActingHub()).toBe(HUB)
    switchTenant(A, () => undefined)
    expect(getActingHub()).toBe('')
    localStorage.setItem(ACTING_KEY, HUB) // another tab acting again
    expect(getActingHub()).toBe('')
  })
})

describe('switching without a reload', () => {
  beforeEach(() => {
    localStorage.clear()
    registerNavigator(null)
  })

  it('without the Workspace operations route, it is a full navigation, as before', () => {
    setSoftSwitch(false)
    const assign = vi.fn()
    vi.stubGlobal('location', { ...window.location, assign })
    const nav = vi.fn()
    registerNavigator(nav)
    goToContext('/inbox')
    expect(assign).toHaveBeenCalledWith('/inbox')
    expect(nav).not.toHaveBeenCalled()
    vi.unstubAllGlobals()
  })

  it('with it, drops the whole cache, remounts the routes and navigates in-app', () => {
    setSoftSwitch(true)
    const nav = vi.fn()
    registerNavigator(nav)
    queryClient.setQueryData(['inbox-conversations', A], [{ id: 'x' }])
    const before = getEpoch()
    const remount = vi.fn()
    const off = subscribeEpoch(remount)
    switchTenant(B)
    off()
    expect(getTenantId()).toBe(B)
    expect(queryClient.getQueryData(['inbox-conversations', A])).toBeUndefined()
    expect(getEpoch()).toBe(before + 1)
    expect(remount).toHaveBeenCalledTimes(1)
    expect(nav).toHaveBeenCalledWith('/')
  })
})
