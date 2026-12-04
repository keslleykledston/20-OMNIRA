import { defineConfig } from 'vitest/config'
import react from '@vitejs/plugin-react'
import path from 'path'

export default defineConfig({
  plugins: [react()],
  test: {
    globals: true,
    // jsdom shadows fetch/Request/AbortController etc. with its own DOM-spec classes, which Node's
    // real fetch/Request reject at the ABI boundary (see src/test-env/jsdom-node-fetch.ts) — this
    // wraps the built-in "jsdom" environment and restores Node's native versions after its setup.
    environment: path.resolve(__dirname, './src/test-env/jsdom-node-fetch.ts'),
    setupFiles: ['./src/setupTests.ts'],
    exclude: ['node_modules', 'dist', 'e2e', 'e2e-real', 'e2e-oidc', 'tests/e2e'],
  },
  resolve: {
    alias: {
      '@': path.resolve(__dirname, './src'),
    },
  },
})
