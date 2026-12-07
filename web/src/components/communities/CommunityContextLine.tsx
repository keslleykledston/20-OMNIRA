import { useQuery } from '@tanstack/react-query'
import { Badge, Icon } from '../primitives'
import { communitiesAPI } from '../../lib/communities'

interface Props {
  groupId: string
}

// Linha de contexto operacional (seção 6 do pacote: comunidade, contratante/empresa, cliente final) — uma
// leitura derivada (ADR-0061 Decisão 4), nunca uma concessão: só mostra o que a própria RLS já deixaria ver.
export function CommunityContextLine({ groupId }: Props) {
  const ctx = useQuery({
    queryKey: ['community-resolve-context', 'group', groupId],
    queryFn: () => communitiesAPI.resolveContext({ groupId }),
    staleTime: 30_000,
  })
  if (ctx.isLoading || !ctx.data) return null

  if (ctx.data.status === 'ambiguous') {
    return (
      <p className="mt-0.5 flex items-center gap-1 text-xs text-status-warning">
        <Icon name="shield-alert" size={12} /> Contexto ambíguo — {ctx.data.reason}
      </p>
    )
  }
  if (!ctx.data.community_name && !ctx.data.account_name) return null
  return (
    <p className="mt-0.5 flex items-center gap-1 text-xs text-text-tertiary">
      {ctx.data.community_name && (
        <Badge variant="default" size="xs">
          {ctx.data.community_name}
        </Badge>
      )}
      {ctx.data.account_name && <span>{ctx.data.account_name}</span>}
    </p>
  )
}
