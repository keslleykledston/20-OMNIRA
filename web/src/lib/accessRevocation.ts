import type { QueryClient } from '@tanstack/react-query';

// CP.09: what the Copilot loaded for one Hub does not stay in the browser once the server says the person's reach changed (event `access` of the Hub's stream, or the stream refused).
// The server decides again on every request; this only removes what the screen would otherwise keep rendering until the next poll (the slow poll stays as the safety net).
const PANEL_CACHES = ['copilot-', 'inbox-context-view', 'crm-company-tickets', 'service-'];

// the admission queries are re-asked (invalidated), not removed: their observer stays mounted and shows the server's new answer
const ADMISSION = ['copilot-delegated-admission', 'hub-copilot-admission'];

function isPanelKeyOf(hubId: string, key: readonly unknown[]): boolean {
  return typeof key[0] === 'string' && !ADMISSION.includes(key[0]) && PANEL_CACHES.some((p) => (key[0] as string).startsWith(p)) && (key.includes(hubId) || key.includes(`delegated:${hubId}`));
}

/**
 * The Copilot panel keeps what it shows (session, answers, proposals, the open ticket, an answer still on its way) in its own state, not in the query cache. This event tells every
 * mounted panel of the Hub to forget all that and ask the server again (CopilotPanel's `accessEpoch`): the server decides what, if anything, comes back.
 */
export const COPILOT_ACCESS_DROPPED_EVENT = 'omnira:copilot-access-dropped';

/**
 * Drops, for one Hub: what every mounted panel holds in its state (event above; an answer still on its way is discarded when it arrives), the in-flight reads of the panel (their late answers are discarded), what it already loaded (messages, tickets, context, proposals), and re-asks the
 * admission so the panel closes when the server no longer admits it. Lists are re-read by the caller (useHubEvents' own refetch).
 */
export async function dropCopilotStateOfHub(qc: QueryClient, hubId: string): Promise<void> {
  if (!hubId) return;
  window.dispatchEvent(new CustomEvent(COPILOT_ACCESS_DROPPED_EVENT, { detail: { hubId } }));
  const predicate = (q: { queryKey: readonly unknown[] }) => isPanelKeyOf(hubId, q.queryKey);
  await qc.cancelQueries({ predicate });
  qc.removeQueries({ predicate });
  void qc.invalidateQueries({ queryKey: ['hub-copilot-admission', hubId] });
  void qc.invalidateQueries({ queryKey: ['copilot-delegated-admission'] });
}
