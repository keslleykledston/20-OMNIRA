import { useMemo } from 'react'
import { useQueries, useQuery } from '@tanstack/react-query'
import { hubAPI, type HubCompanyOption, type HubSummary } from '../lib/hub'
import { softSwitchEnabled } from '../lib/workspaceContext'
import { OPS_KEY, waitingAcrossOperations, workspaceOpsAPI } from '../lib/workspaceOps'

const REFRESH_MS = 60_000

// How many conversations wait for an answer across the instances a person attends through their Hubs: the badge of the "Conversas" menu item. DISPLAY ONLY: the
// number is `companies[].unanswered` as the server counted it under this person's own session (include=company_counts), never a sum of lists in the browser.
// It shares its cache entry with the instance tabs of ConversationsEntry (same key, same request), so a screen showing both asks once. The same instance served by
// two Hubs counts once (the first Hub keeps the number, like the tab), so the same conversations are never added twice.
export function waitingAcross(perHub: (HubCompanyOption[] | undefined)[]): number {
  const seen = new Set<string>()
  let total = 0
  for (const companies of perHub) {
    for (const c of companies ?? []) {
      if (seen.has(c.id)) continue
      seen.add(c.id)
      total += c.unanswered ?? 0
    }
  }
  return total
}

// W5/W6: where the server offers the Workspace operations (GET /me/operations), the number is what IT counted per operation (include=waiting), the same
// cache entry as the operations of "Conversas"; the per-Hub probe below is only the fallback of an environment without that route.
export function useHubWaiting(hubs: HubSummary[], enabled = true): number {
  const opsOn = softSwitchEnabled()
  const ops = useQuery({
    queryKey: [OPS_KEY],
    queryFn: workspaceOpsAPI.list,
    enabled: enabled && opsOn,
    refetchInterval: REFRESH_MS,
    retry: false,
  })
  const probes = useQueries({
    queries: hubs.map((h) => ({
      queryKey: ['hub-companies-probe', h.id],
      enabled: enabled && !opsOn,
      queryFn: () => hubAPI.inbox(h.id, undefined, [], 1, undefined, '', 'company_counts'),
      staleTime: 10_000,
      refetchInterval: REFRESH_MS,
      retry: false,
    })),
  })
  // What a failed or switched-off read left in the cache is not shown: after a revocation (the read now fails) or while attending one instance the number is 0,
  // never the last number that was true when the person still had the access.
  const data = probes.map((p) => (enabled && !p.isError ? p.data?.companies : undefined))
  const key = JSON.stringify(data.map((d) => (d ?? []).map((c) => [c.id, c.unanswered ?? 0])))
  // eslint-disable-next-line react-hooks/exhaustive-deps
  const fromProbes = useMemo(() => waitingAcross(data), [key])
  if (opsOn) return enabled && !ops.isError ? waitingAcrossOperations(ops.data) : 0
  return fromProbes
}
