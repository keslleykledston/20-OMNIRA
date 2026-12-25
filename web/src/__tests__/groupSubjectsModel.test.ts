import { describe, expect, it } from 'vitest'
import { buildResolveBody, canReopenSubject, describeSubjectError, isOpenSubject, isSubjectConflict, slaBadge } from '../lib/groupSubjects'

describe('groupSubjects model', () => {
  it('labels the SLA in words and shows nothing when there is no target', () => {
    expect(slaBadge({ state: 'ok' })?.text).toBe('No prazo')
    expect(slaBadge({ state: 'at_risk' })?.text).toBe('Em risco')
    expect(slaBadge({ state: 'breached' })?.text).toBe('Vencido')
    expect(slaBadge({ state: 'none', reason: 'no_policy' })).toBeNull()
    expect(slaBadge(undefined)).toBeNull()
  })

  it('shows the due date only when the server sent one', () => {
    expect(slaBadge({ state: 'ok' })?.detail).toBeUndefined()
    expect(slaBadge({ state: 'breached', sla_due_at: '2026-12-20T10:00:00Z' })?.detail).toMatch(/^Prazo: /)
  })

  it('never implies the obligations: the field is absent unless asked for', () => {
    expect(buildResolveBody('  feito  ', false)).toEqual({ status: 'resolved', resolution: 'feito' })
    expect('resolve_obligations' in buildResolveBody('x', false)).toBe(false)
    expect(buildResolveBody('x', true)).toEqual({ status: 'resolved', resolution: 'x', resolve_obligations: true })
  })

  it('knows what is open and what can be reopened', () => {
    expect(isOpenSubject({ status: 'waiting' })).toBe(true)
    expect(isOpenSubject({ status: 'resolved' })).toBe(false)
    expect(canReopenSubject({ status: 'resolved' })).toBe(true)
    expect(canReopenSubject({ status: 'closed' })).toBe(false)
  })

  it('treats 409 and 412 as a conflict', () => {
    expect(isSubjectConflict({ response: { status: 412 } })).toBe(true)
    expect(isSubjectConflict({ response: { status: 409 } })).toBe(true)
    expect(isSubjectConflict({ response: { status: 500 } })).toBe(false)
    expect(describeSubjectError({ response: { status: 412 } })).toMatch(/alterado por outra pessoa/)
  })
})
