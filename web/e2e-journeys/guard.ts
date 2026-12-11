// The journey harnesses act on whatever the E2E_* variables point at (they create connections and tickets, revoke grants, drive the CRM simulator). They exist ONLY for the
// disposable stack scripts/e2e-journeys.sh brings up, so a run is refused unless every URL is loopback and the run marker the script writes is present.
export function assertDisposableTarget(env: Record<string, string | undefined>): void {
  const urls = ['E2E_BASE_URL', 'E2E_KC_URL', 'E2E_CTL_URL', 'E2E_CRM_URL'];
  const problems: string[] = [];
  for (const k of urls) {
    const v = env[k];
    if (!v) { problems.push(`${k} is not set`); continue; }
    let host = '';
    try { host = new URL(v).hostname; } catch { problems.push(`${k} is not a URL`); continue; }
    if (!['localhost', '[::1]', '::1'].includes(host) && !/^127(\.\d{1,3}){3}$/.test(host)) problems.push(`${k} points at ${host}, not loopback`);
  }
  if (!/^jrn-\d+$/.test(env.E2E_RUN ?? '')) problems.push('E2E_RUN (the disposable-run marker written by scripts/e2e-journeys.sh) is missing');
  if (problems.length) throw new Error(`refusing to run the journeys outside the disposable stack: ${problems.join('; ')}`);
}
