import { defineConfig } from 'vitest/config'
import react from '@vitejs/plugin-react'
import path from 'path'

export default defineConfig({
  plugins: [react()],
  // The managed worktree mounts node_modules read-only; keep Vite/Vitest caches outside that symlink.
  cacheDir: '/tmp/omnira-copilot-vite-cache',
  test: {
    globals: true,
    // jsdom shadows fetch/Request/AbortController etc. with its own DOM-spec classes, which Node's
    // real fetch/Request reject at the ABI boundary (see src/test-env/jsdom-node-fetch.ts) — this
    // wraps the built-in "jsdom" environment and restores Node's native versions after its setup.
    environment: path.resolve(__dirname, './src/test-env/jsdom-node-fetch.ts'),
    setupFiles: ['./src/setupTests.ts'],
    exclude: ['node_modules', 'dist', 'e2e', 'e2e-real', 'e2e-oidc', 'e2e-journeys', 'e2e-copilot', 'e2e-hml', 'tests/e2e'],
    // This host has 8 cores but only ~7GB RAM, often already under memory pressure from the other
    // services it runs (see docs/ops/ for the full stack) — vitest's default thread count (one per
    // core) was oversubscribing it, causing random waitFor() timeouts under load: a different single
    // test failing on most full-suite runs, always passing alone. Capping concurrency fixed it.
    poolOptions: {
      threads: {
        maxThreads: 2,
        minThreads: 1,
      },
    },
  },
  resolve: {
    alias: {
      '@': path.resolve(__dirname, './src'),
    },
  },
})
