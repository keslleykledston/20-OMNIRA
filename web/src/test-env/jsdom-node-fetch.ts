import { builtinEnvironments } from 'vitest/environments'

type SetupOptions = Parameters<typeof builtinEnvironments.jsdom.setup>[1]

// Vitest's built-in "jsdom" environment shadows AbortController/AbortSignal with jsdom's own
// DOM-spec classes (vitest/dist/vendor keeps them in its override list). Node's own fetch/Request
// validate a `signal` option against NODE's AbortSignal class, not whatever is on globalThis at
// call time, so a jsdom-made AbortController's signal is rejected with "RequestInit: Expected
// signal to be an instance of AbortSignal" — hit on every react-router data-router navigation
// (it builds a Request internally for every `navigate()` call; see FLOW-501's unsaved-edits guard).
//
// This file's own top-level scope runs in the worker's plain Node realm, before jsdom's `setup()`
// has shadowed anything — so the native classes captured here are the real ones, reused for every
// test file in this worker (jsdom's own teardown restores the shadow between files; capturing once,
// at first import, is enough since re-running setup() each file produces the same native classes).
const NATIVE_KEYS = [
  'fetch', 'Request', 'Response', 'Headers', 'FormData', 'AbortController', 'AbortSignal', 'Blob', 'File',
] as const
const native: Partial<Record<(typeof NATIVE_KEYS)[number], unknown>> = {}
for (const key of NATIVE_KEYS) native[key] = (globalThis as Record<string, unknown>)[key]

export default {
  name: 'jsdom-node-fetch',
  transformMode: builtinEnvironments.jsdom.transformMode,
  async setup(global: typeof globalThis, options: SetupOptions) {
    const result = await builtinEnvironments.jsdom.setup(global, options)
    for (const key of NATIVE_KEYS) (global as Record<string, unknown>)[key] = native[key]
    return result
  },
}
