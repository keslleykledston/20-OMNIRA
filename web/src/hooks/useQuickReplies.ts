import { useQuery } from '@tanstack/react-query'
import { quickRepliesAPI, type QuickReply } from '../lib/quickReplies'
import { getActingHub } from '../lib/acting'
import { getTenantId } from '../lib/session'
import type { DelegatedTarget } from '../lib/acting'

/**
 * As respostas rápidas que o composer oferece para uma conversa: as da empresa e as da fila dela. Uma falha (sem permissão, rede) só desliga a lista:
 * o "/" volta a ser um caractere comum e nada no atendimento depende disto.
 */
export function useQuickReplies(queueId: string | undefined, target?: DelegatedTarget, enabled = true): QuickReply[] | undefined {
  const tenant = target?.tenantId ?? getTenantId()
  const hub = target?.hubId ?? getActingHub()
  const q = useQuery({
    queryKey: ['quick-replies', tenant, hub || 'member', queueId || 'none'],
    queryFn: () => quickRepliesAPI.forConversation(queueId, target),
    enabled: enabled && !!tenant,
    staleTime: 60_000,
    retry: false,
  })
  return q.data
}
