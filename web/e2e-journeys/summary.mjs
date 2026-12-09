// Prints one line per journey from the Playwright JSON report (+ the J21/J22 script results): status, classification, title.
import fs from 'node:fs';
const [, , reports, scripts] = process.argv;
const rows = new Map();
const walk = (suite) => {
  for (const s of suite.suites ?? []) walk(s);
  for (const spec of suite.specs ?? []) {
    const m = spec.title.match(/^(C?J\d\d)\b/);
    if (!m) continue;
    const res = spec.tests?.[0]?.results?.at(-1);
    const cls = (spec.tests?.[0]?.annotations ?? []).find((a) => a.type === 'class')?.description ?? '?';
    const status = res?.status === 'passed' ? 'PASS' : res ? res.status.toUpperCase() : 'NOT RUN';
    rows.set(m[1], `${m[1]} ${status.padEnd(8)} [${cls}] ${spec.title.slice(m[1].length + 1)}${res?.duration ? ` (${(res.duration / 1000).toFixed(1)}s)` : ''}`);
  }
};
for (const report of reports.split(',')) if (fs.existsSync(report)) walk(JSON.parse(fs.readFileSync(report, 'utf8')));
if (scripts && fs.existsSync(scripts)) for (const l of fs.readFileSync(scripts, 'utf8').split('\n').filter(Boolean)) rows.set(l.slice(0, 3), `${l.slice(0, 3)} ${l.slice(4)}`);
for (const k of [...rows.keys()].sort()) console.log(rows.get(k));
