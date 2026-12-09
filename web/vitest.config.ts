import { defineConfig } from 'vitest/config'
import react from '@vitejs/plugin-react'
import path from 'path'

export default defineConfig({
  plugins: [react()],
  // The managed worktree mounts node_modules read-only; keep Vite/Vitest caches outside that symlink.
  cacheDir: '/tmp/omnira-copilot-vite-cache',
  test: {
    globals: true,
    environment: 'jsdom',
    setupFiles: ['./src/setupTests.ts'],
    exclude: ['node_modules', 'dist', 'e2e', 'e2e-real', 'e2e-oidc', 'e2e-journeys', 'tests/e2e'],
  },
  resolve: {
    alias: {
      '@': path.resolve(__dirname, './src'),
    },
  },
})
