import axios from 'axios'
import { API_BASE } from './config'
import { authHeaders, getTenantId, handleUnauthorized, isUnauthorized } from './session'

export type QueueMode = 'manual' | 'round_robin' | 'least_loaded'

// Mirrors QueueItem in internal/tenancy/adapters/queues_http.go. The UI calls
// queues "filas". member_count / available_count are queue ELIGIBILITY, not
// presence (who is online lives in /agents/presence).
export interface Queue {
  id: string
  name: string
  mode: QueueMode
  is_default: boolean
  member_count: number
  available_count: number
  open_conversation_count: number
  created_at: string
  updated_at: string
}

export interface QueuePatch {
  name?: string
  mode?: QueueMode
  is_default?: boolean
}

const base = () => `${API_BASE}/tenants/${getTenantId()}/queues`

async function call<T>(fn: () => Promise<{ data: T }>): Promise<T> {
  try {
    return (await fn()).data
  } catch (err) {
    if (isUnauthorized(err)) handleUnauthorized()
    throw err
  }
}

export const queuesAPI = {
  list: () =>
    call<{ items: Queue[] }>(() => axios.get(base(), { headers: authHeaders() })).then((r) => r.items),
  // the queues a conversation can be sent to: names only, open to any agent (list needs agent.read, which a plain agent does not have)
  options: () =>
    call<{ items: Pick<Queue, 'id' | 'name' | 'mode' | 'is_default'>[] }>(() =>
      axios.get(`${API_BASE}/tenants/${getTenantId()}/inbox/queue-options`, { headers: authHeaders() }),
    ).then((r) => r.items),
  create: (body: { name: string; mode: QueueMode; is_default: boolean }) =>
    call<Queue>(() => axios.post(base(), body, { headers: authHeaders() })),
  update: (id: string, patch: QueuePatch) =>
    call<Queue>(() => axios.patch(`${base()}/${id}`, patch, { headers: authHeaders() })),
  remove: (id: string) => call<void>(() => axios.delete(`${base()}/${id}`, { headers: authHeaders() })),
}

// ADR-0043 (S2): which queue ("fila") a channel line sends NEW conversations to. A line absent from the list uses the default.
export interface LineQueue {
  connection_id: string
  queue_id: string
}

export const lineQueuesAPI = {
  list: () =>
    call<{ items: LineQueue[] }>(() => axios.get(`${base()}/lines`, { headers: authHeaders() })).then((r) => r.items),
  // queueId null clears the rule: the line goes back to the default queue
  set: (connectionId: string, queueId: string | null) =>
    call<LineQueue>(() =>
      axios.put(`${API_BASE}/tenants/${getTenantId()}/channels/lines/${connectionId}/queue`, { queue_id: queueId }, { headers: authHeaders() }),
    ),
}

// The API answers with short plain-text reasons; the screen shows a sentence the
// operator can act on instead of the raw text.
export function queueErrorMessage(err: any, fallback = 'Não foi possível concluir a alteração.'): string {
  const status = err?.response?.status
  const text = typeof err?.response?.data === 'string' ? err.response.data.toLowerCase() : ''
  if (status === 403) return 'Você não tem permissão para alterar filas.'
  if (status === 404) return 'Esta fila não existe mais. Atualize a página.'
  if (status === 400) return 'Confira o nome: use de 1 a 60 caracteres.'
  if (status === 409) {
    if (text.includes('already exists')) return 'Já existe uma fila com esse nome.'
    if (text.includes('unsetting') || text.includes('choose another queue')) {
      return 'Para trocar a fila padrão, escolha outra fila como padrão.'
    }
    if (text.includes('default queue cannot be deleted')) {
      return 'A fila padrão não pode ser excluída. Defina outra como padrão antes.'
    }
    if (text.includes('still has conversations')) return 'Esta fila ainda tem conversas e não pode ser excluída.'
    if (text.includes('channel line still sends')) return 'Um canal ainda envia conversas novas para esta fila. Mude o canal antes de excluir.'
    if (text.includes('quick replies')) return 'Esta fila tem respostas rápidas. Em Configurações > Respostas rápidas, mova-as para outra fila antes de excluir.'
    if (text.includes('routing engine')) return 'A estratégia Menor carga exige o motor de roteamento, que não está ligado neste ambiente.'
  }
  return fallback
}
