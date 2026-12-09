import { useQuery } from '@tanstack/react-query'
import { tenantsAPI } from '../lib/tenants'

// The tenants of the signed-in user. Shared by the switcher and the tenant card.
// refreshMs: pages that must notice a lost membership quickly (the Conversas tabs) ask for a periodic re-read.
// retryOnMount: false — after a failed read, a component that mounts must NOT refetch: with no data the refetch puts the query back in "pending", and the
// Conversas entry (which shows a loading screen while pending) unmounts and remounts its workspace, whose own useMyTenants refetches again: an endless loop of
// requests. The periodic refetch (refreshMs) still retries.
export function useMyTenants(refreshMs?: number) {
  return useQuery({ queryKey: ['my-tenants'], queryFn: tenantsAPI.mine, staleTime: 5 * 60_000, retry: false, retryOnMount: false, refetchInterval: refreshMs })
}
