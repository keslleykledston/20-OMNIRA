import { describe, expect, it } from 'vitest';
import { QueryClient } from '@tanstack/react-query';
import { dropCopilotStateOfHub } from '../lib/accessRevocation';

// What the Copilot loaded for ONE Hub is dropped when its access changes; other Hubs and unrelated caches stay.
describe('dropCopilotStateOfHub', () => {
  it('removes the panel caches of that Hub, cancels in-flight reads, and leaves the rest alone', async () => {
    const qc = new QueryClient();
    qc.setQueryData(['copilot-conversation', 't1', 'c1', 'hub-1'], { x: 1 });
    qc.setQueryData(['crm-company-tickets', 't1', 'c1', 'co', 'all', 1, '', 'hub-1'], { tickets: [] });
    qc.setQueryData(['service-session', 'delegated:hub-1', 't1'], { id: 's' });
    qc.setQueryData(['copilot-conversation', 't1', 'c1', 'hub-2'], { x: 2 });
    qc.setQueryData(['hub-inbox', 'hub-1'], { items: [] });
    qc.setQueryData(['copilot-delegated-admission', 't1', 'hub-1', 'c1'], { ok: true });
    // an in-flight read of the panel: its late answer must not land
    let release!: (v: string) => void;
    const pending = qc.fetchQuery({ queryKey: ['inbox-context-view', 't1', 'c1', 'hub-1'], queryFn: () => new Promise<string>((r) => (release = r)) }).catch(() => 'cancelled');
    await dropCopilotStateOfHub(qc, 'hub-1');
    release('late');
    await pending;
    expect(qc.getQueryData(['copilot-conversation', 't1', 'c1', 'hub-1'])).toBeUndefined();
    expect(qc.getQueryData(['crm-company-tickets', 't1', 'c1', 'co', 'all', 1, '', 'hub-1'])).toBeUndefined();
    expect(qc.getQueryData(['service-session', 'delegated:hub-1', 't1'])).toBeUndefined();
    expect(qc.getQueryData(['inbox-context-view', 't1', 'c1', 'hub-1'])).toBeUndefined();
    expect(qc.getQueryData(['copilot-conversation', 't1', 'c1', 'hub-2'])).toEqual({ x: 2 });
    expect(qc.getQueryState(['copilot-delegated-admission', 't1', 'hub-1', 'c1'])?.isInvalidated).toBe(true); // re-asked, not removed: its observer shows the server's new answer
    expect(qc.getQueryData(['hub-inbox', 'hub-1'])).toEqual({ items: [] }); // the lists are re-read by their owner, not dropped here
  });
});
