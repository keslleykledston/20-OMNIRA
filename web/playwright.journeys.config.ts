import { defineConfig, devices } from '@playwright/test';

// The 22 operational journeys (docs/product/PRODUCT-RECOVERY.md §8) against the REAL stack scripts/e2e-journeys.sh brings up
// (PostgreSQL, NATS, Keycloak, omnira-api, omnira-worker, the built web app); WhatsApp/CRM/clamd are the SIMULATORS in e2e-journeys/fake-providers.mjs.
const out = process.env.E2E_OUT ?? '/tmp/pw-journeys-out';
export default defineConfig({
  testDir: './e2e-journeys',
  fullyParallel: false,
  workers: 1,
  retries: 0,
  reporter: [['list'], ['json', { outputFile: `${out}/results.json` }]],
  outputDir: `${out}/artifacts`,
  timeout: 120_000,
  expect: { timeout: 15_000 },
  use: { baseURL: process.env.E2E_BASE_URL, trace: 'retain-on-failure', screenshot: 'only-on-failure', ignoreHTTPSErrors: true },
  projects: [{ name: 'chromium', use: { ...devices['Desktop Chrome'] } }],
});
