import { defineConfig, devices } from '@playwright/test';
import { assertDisposableTarget } from './e2e-journeys/guard';

assertDisposableTarget(process.env);

// HML.01: browser pass (Chromium, 1440x900) against the KEPT synthetic stack of scripts/e2e-journeys.sh --copilot --keep (COPILOT_PHASE=on: every Copilot flag ON; Gemini, the K3G CRM,
// WhatsApp and clamd are the simulators of e2e-journeys/fake-providers.mjs). Nothing here brings the stack up or down.
const out = process.env.E2E_OUT ?? '/tmp/pw-hml01';
export default defineConfig({
  testDir: './e2e-hml',
  fullyParallel: false,
  workers: 1,
  retries: 0,
  reporter: [['list'], ['json', { outputFile: `${out}/results-playwright.json` }]],
  outputDir: `${out}/artifacts`,
  timeout: 180_000,
  expect: { timeout: 15_000 },
  use: { baseURL: process.env.E2E_BASE_URL, trace: 'off', screenshot: 'only-on-failure', ignoreHTTPSErrors: false, viewport: { width: 1440, height: 900 } },
  projects: [{ name: 'chromium', use: { ...devices['Desktop Chrome'], viewport: { width: 1440, height: 900 } } }],
});
