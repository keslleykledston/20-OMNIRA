import { useEffect, useRef } from 'react'
import { useQuery, useQueryClient } from '@tanstack/react-query'
import { copilotAPI, copilotDelegatedFlag, copilotPanelFlag } from '../lib/copilot'
import type { DelegatedTarget } from '../lib/acting'
import type { HubItemDetail } from '../lib/hub'

// Whether the Hub's own inbox shows the SAME Copilot panel (Contexto | Chamados | Copiloto) for the attendance opened in it, working on that item's company through the Hub
// (CP.03 for the Hub's inbox). The same rule the workspace of an instance entered as a Hub agent follows (InboxWorkspace):
//   1. both browser opt-ins are on (`omnira.copilot.panel` and `omnira.copilot.delegated`, or their VITE_ equivalents) — otherwise the details pane stays exactly as it was;
//   2. the SERVER said the grant holds `copilot.use` for this company (HubItemDetail.access.keys: the grant AND the contract's ceiling; display only);
//   3. the server ADMITS the Copilot for this conversation (the status answers 200: the switch, the contract, the grant, the key and the conversation's visibility all allow it).
// Anything else keeps the details pane that was there. Nothing here authorizes anything: every request of the panel is decided again by the server, and the frontend never
// picks a company — the target is the item's own (`detail.tenant.id`), never the session's.
export const COPILOT_USE_KEY = 'copilot.use'

// the caches the panel fills for ONE Hub + company (see CopilotPanel/ServiceSessionPanel keys): dropped when the Copilot is no longer admitted there
const PANEL_CACHES = ['copilot-', 'inbox-context-view', 'crm-company-tickets', 'service-session', 'service-tasks']

export function useHubCopilot(detail: HubItemDetail | undefined): { enabled: boolean; target?: DelegatedTarget; can: (key: string) => boolean } {
  const qc = useQueryClient()
  const keys = detail?.access.keys ?? []
  const hubId = detail?.access.hub_id ?? ''
  const tenantId = detail?.tenant.id ?? ''
  const conversationId = detail?.conversation.id ?? ''
  const target: DelegatedTarget | undefined = hubId && tenantId ? { hubId, tenantId } : undefined
  const flags = copilotPanelFlag() && copilotDelegatedFlag()
  const holdsKey = keys.includes(COPILOT_USE_KEY)
  const admission = useQuery({
    queryKey: ['hub-copilot-admission', hubId, tenantId, conversationId],
    queryFn: () => copilotAPI.status(conversationId, target),
    enabled: flags && holdsKey && !!target && !!conversationId,
    retry: false,
    staleTime: 0, // a revoked grant is noticed on the next look, not served from memory
    refetchInterval: 15_000,
  })
  const enabled = flags && holdsKey && !!target && admission.isSuccess

  // The grant lost the key, or the server stopped admitting the Copilot for this item, while the panel was open for this Hub + company: what the panel loaded for them does not stay
  // in memory. Only that transition drops anything (an item that never had the Copilot, or the next item still being admitted, touches no cache).
  const admittedFor = useRef('')
  const scopeId = `${hubId}:${tenantId}`
  const lost = flags && !!target && (!holdsKey || admission.isError)
  useEffect(() => {
    if (enabled) {
      admittedFor.current = scopeId
      return
    }
    if (!lost || admittedFor.current !== scopeId) return
    admittedFor.current = ''
    qc.removeQueries({
      predicate: (q) => {
        const k = q.queryKey as unknown[]
        return typeof k[0] === 'string' && PANEL_CACHES.some((p) => (k[0] as string).startsWith(p)) && k.includes(tenantId) && (k.includes(hubId) || k.includes(`delegated:${hubId}`))
      },
    })
  }, [enabled, lost, scopeId, hubId, tenantId, qc])

  return { enabled, target, can: (key: string) => keys.includes(key) }
}
