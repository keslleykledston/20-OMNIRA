import { describe, expect, it } from 'vitest'
import { assertDisposableTarget } from '../../e2e-journeys/guard'

const ok = { E2E_BASE_URL: 'http://127.0.0.1:41001', E2E_KC_URL: 'http://127.0.0.1:41002', E2E_CTL_URL: 'http://127.0.0.1:41003', E2E_CRM_URL: 'http://127.0.0.1:41004', E2E_RUN: 'jrn-12345' }

describe('journey harness guard (Codex CP.07)', () => {
  it('accepts the disposable stack', () => { expect(() => assertDisposableTarget(ok)).not.toThrow() })
  it('refuses a non-loopback target', () => {
    expect(() => assertDisposableTarget({ ...ok, E2E_BASE_URL: 'https://omnira.k3gsolutions.com.br' })).toThrow(/not loopback/)
    expect(() => assertDisposableTarget({ ...ok, E2E_CRM_URL: 'http://10.0.0.5:3000' })).toThrow(/not loopback/)
  })
  it('refuses a run without the disposable-run marker or with unset URLs', () => {
    expect(() => assertDisposableTarget({ ...ok, E2E_RUN: '' })).toThrow(/marker/)
    expect(() => assertDisposableTarget({ ...ok, E2E_RUN: 'prod' })).toThrow(/marker/)
    expect(() => assertDisposableTarget({ ...ok, E2E_CTL_URL: undefined })).toThrow(/not set/)
  })
})
