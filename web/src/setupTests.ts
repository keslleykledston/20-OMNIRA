import '@testing-library/jest-dom/vitest'
import { beforeEach } from 'vitest'

// The operation a tab works in lives in sessionStorage (lib/workspaceContext.ts). jsdom keeps it between the tests of a file, so every test
// starts as a fresh tab: what it puts in localStorage is what the app reads.
beforeEach(() => {
  try {
    window.sessionStorage.clear()
  } catch {
    // no DOM in this test environment
  }
})
