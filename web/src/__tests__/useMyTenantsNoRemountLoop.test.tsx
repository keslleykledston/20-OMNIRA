import { describe, it, expect, vi } from 'vitest'
import { render, waitFor } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { useEffect } from 'react'
import { tenantsAPI } from '../lib/tenants'
import { useMyTenants } from '../hooks/useMyTenants'

// Reproduces the Conversas loop: a parent that shows "loading" while the tenants query is pending, and a child that also reads the tenants.
function Child() {
  useMyTenants()
  return <div>workspace</div>
}
function Parent({ onRender }: { onRender: () => void }) {
  const q = useMyTenants()
  useEffect(onRender)
  if (q.isLoading) return <div>loading</div>
  return <Child />
}

describe('useMyTenants after a failed read', () => {
  it('does not refetch each time a consumer mounts (no request loop)', async () => {
    const mine = vi.spyOn(tenantsAPI, 'mine').mockRejectedValue(new Error('500'))
    const qc = new QueryClient()
    let renders = 0
    const { findByText } = render(<QueryClientProvider client={qc}><Parent onRender={() => { renders++ }} /></QueryClientProvider>)
    await findByText('workspace')
    await new Promise((r) => setTimeout(r, 300))
    await waitFor(() => expect(mine).toHaveBeenCalledTimes(1))
    expect(renders).toBeLessThan(10)
    mine.mockRestore()
  })
})
