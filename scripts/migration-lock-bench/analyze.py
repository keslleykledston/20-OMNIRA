#!/usr/bin/env python3
"""analyze.py <outdir>: per-migration wall time, writer latency while each migration ran, lock waits seen by the sampler."""
import sys, os, re, glob, datetime as dt

out = sys.argv[1]
day = dt.date.today()

def t(hms):  # HH:MM:SS.mmm (host local) -> epoch
    h, m, s = hms.split(':')
    return dt.datetime.combine(day, dt.time(int(h), int(m), int(float(s)), int((float(s) % 1) * 1e6))).timestamp()

migs = []
cur = None
for line in open(os.path.join(out, 'mig.log')):
    m = re.match(r'== (\S+) start (\S+)', line)
    if m:
        cur = {'f': os.path.basename(m.group(1)), 's': t(m.group(2)), 'stmts': []}
        continue
    m = re.match(r'== (\S+) exit=(\d+) end (\S+)', line)
    if m:
        cur['e'] = t(m.group(3)); cur['rc'] = m.group(2); migs.append(cur); continue
    m = re.match(r'Time: ([\d.]+) ms', line)
    if m and cur:
        cur['stmts'].append(float(m.group(1)))
    if cur and ('ERROR' in line or 'FATAL' in line):
        cur.setdefault('err', line.strip())

txs = {}
for f in [x for x in glob.glob(os.path.join(out, '*.*')) if re.search(r'/(ingest|send|read)\.\d+(\.\d+)?$', x)]:
    name = os.path.basename(f).split('.')[0]
    if name not in ('ingest', 'send', 'read'):
        continue
    for line in open(f):
        p = line.split()
        if len(p) < 6:
            continue
        lat = int(p[2]) / 1e6 if p[2].isdigit() else None
        end = int(p[4]) + int(p[5]) / 1e6
        if lat is None:
            continue
        txs.setdefault(name, []).append((end - lat, end, lat))

def pct(v, q):
    v = sorted(v)
    return v[min(len(v) - 1, int(q * len(v)))] if v else 0

print('migration | rc | wall s | slowest stmt s | ingest max/p50 s (n) | send max/p50 s (n) | read max s (n)')
for m in migs:
    row = [m['f'].replace('.up.sql', ''), m['rc'], '%.2f' % (m['e'] - m['s']), '%.2f' % (max(m['stmts'] or [0]) / 1000)]
    for k in ('ingest', 'send', 'read'):
        # transactions that were in flight while this migration ran
        v = [lat for s, e, lat in txs.get(k, []) if e >= m['s'] and s <= m['e']]
        row.append('%.2f/%.3f (%d)' % (max(v or [0]), pct(v, .5), len(v)) if k != 'read' else '%.2f (%d)' % (max(v or [0]), len(v)))
    print(' | '.join(row) + ((' | ' + m['err']) if 'err' in m else ''))

for k, v in txs.items():
    lat = [x[2] for x in v]
    print('%s: n=%d max=%.2fs p50=%.3fs p99=%.3fs >1s=%d >5s=%d' % (k, len(lat), max(lat), pct(lat, .5), pct(lat, .99), sum(1 for x in lat if x > 1), sum(1 for x in lat if x > 5)))

# lock waits from the sampler: longest wait seen per (waiter app, relation, mode)
waits = {}
held = {}
for line in open(os.path.join(out, 'locks.csv')):
    p = line.strip().split(',')
    if len(p) != 7:
        continue
    ts, app, pid, rel, mode, granted, age = p
    if granted == 'f':
        k = (app, rel, mode)
        waits[k] = max(waits.get(k, 0), float(age or 0))
    elif app == 'migrate':
        k = (rel, mode)
        a, b = held.get(k, (ts, ts))
        held[k] = (min(a, ts), max(b, ts))
print('\nwaits (waiter app, relation, mode): longest statement age while waiting, s')
for k, v in sorted(waits.items(), key=lambda x: -x[1]):
    print('  %-8s %-28s %-24s %.2f' % (k[0], k[1], k[2], v))
print('\nlocks held by the migration (relation, mode): first..last sample')
for k, v in sorted(held.items(), key=lambda x: x[1][0]):
    print('  %-28s %-24s %s .. %s' % (k[0], k[1], v[0], v[1]))
