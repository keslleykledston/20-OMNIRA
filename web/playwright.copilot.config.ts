import { defineConfig, devices } from '@playwright/test';
import { assertDisposableTarget } from './e2e-journeys/guard';

assertDisposableTarget(process.env);

// The Copilot journeys (CP.05) against the REAL stack scripts/e2e-journeys.sh --copilot brings up (PostgreSQL, NATS, Keycloak, omnira-api, omnira-worker, the built web
// app). Gemini, the K3G CRM, WhatsApp and clamd are the SIMULATORS in e2e-journeys/fake-providers.mjs. COPILOT_PHASE=on: every Copilot flag ON; off: the api was restarted with them OFF.
const out = process.env.E2E_OUT ?? '/tmp/pw-copilot-out';
const phase = process.env.COPILOT_PHASE ?? 'on';
export default defineConfig({
  testDir: './e2e-copilot',
  fullyParallel: false,
  workers: 1,
  retries: 0,
  reporter: [['list'], ['json', { outputFile: `${out}/results-${phase}.json` }]],
  outputDir: `${out}/artifacts-${phase}`,
  timeout: 120_000,
  expect: { timeout: 15_000 },
  use: { baseURL: process.env.E2E_BASE_URL, trace: process.env.COPILOT_KEEP_TRACES === '1' ? 'retain-on-failure' : 'off', screenshot: 'only-on-failure', ignoreHTTPSErrors: true },
  projects: [{ name: 'chromium', use: { ...devices['Desktop Chrome'] } }],
});
