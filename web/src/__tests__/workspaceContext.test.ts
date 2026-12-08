import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { getTenantId, TENANT_KEY } from '../lib/session'
import { ACTING_KEY, ACTING_NAME_KEY, getActingHub } from '../lib/acting'
import { enterDelegatedInstance, leaveDelegatedInstance, switchTenant } from '../lib/tenants'
import { queryClient } from '../lib/queryClient'
import { getEpoch, goToContext, pinTabContext, registerNavigator, registerUnsavedWork, setSoftSwitch, subscribeEpoch } from '../lib/workspaceContext'
import { saveSession } from '../lib/session'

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

  it('with a write in flight, falls back to a full navigation (no continuation may go out in the new operation)', () => {
    setSoftSwitch(true)
    const nav = vi.fn()
    registerNavigator(nav)
    const assign = vi.fn()
    vi.stubGlobal('location', { ...window.location, assign })
    const spy = vi.spyOn(queryClient, 'isMutating').mockReturnValue(1)
    goToContext('/inbox')
    expect(assign).toHaveBeenCalledWith('/inbox')
    expect(nav).not.toHaveBeenCalled()
    spy.mockRestore()
    vi.unstubAllGlobals()
  })

  it('unsaved work: declining keeps the operation untouched; accepting switches', () => {
    setSoftSwitch(true)
    const nav = vi.fn()
    registerNavigator(nav)
    localStorage.setItem(TENANT_KEY, A)
    pinTabContext(KEYS)
    const release = registerUnsavedWork()
    const confirm = vi.spyOn(window, 'confirm').mockReturnValue(false)
    switchTenant(B)
    expect(getTenantId()).toBe(A)
    expect(nav).not.toHaveBeenCalled()
    confirm.mockReturnValue(true)
    switchTenant(B)
    expect(getTenantId()).toBe(B)
    expect(nav).toHaveBeenCalledWith('/')
    release()
    confirm.mockRestore()
  })

  it('unsaved work: leaving a delegated instance asks too, and declining keeps acting', () => {
    localStorage.setItem(TENANT_KEY, A)
    pinTabContext(KEYS)
    enterDelegatedInstance(B, 'hub-1', 'Hub', () => undefined)
    const release = registerUnsavedWork()
    const confirm = vi.spyOn(window, 'confirm').mockReturnValue(false)
    expect(leaveDelegatedInstance([{ id: A, legal_name: 'A' }])).toBe(false)
    expect(getActingHub()).toBe('hub-1')
    confirm.mockReturnValue(true)
    expect(leaveDelegatedInstance([{ id: A, legal_name: 'A' }])).toBe(true)
    expect(getActingHub()).toBe('')
    release()
    confirm.mockRestore()
  })
})

describe('sign-in', () => {
  it('never starts acting for a hub left over from a session that ended without signing out', () => {
    localStorage.clear()
    localStorage.setItem(ACTING_KEY, HUB)
    pinTabContext(KEYS)
    saveSession('t', A, { id: 'u1' })
    expect(getActingHub()).toBe('')
    expect(localStorage.getItem(ACTING_KEY)).toBeNull()
  })
})
