import axios from 'axios'
import { authHeaders, handleUnauthorized, isUnauthorized } from './session'
import { scopedHeaders, tenantBase, type DelegatedTarget } from './acting'

// Respostas rápidas (migration 000225). Espelha internal/quickreplies/adapters. Quem atende lê; tenant.manage cria e edita; nada é apagado (desativa).
// O composer só INSERE o texto no campo: nunca envia sozinho.

export interface QuickReply {
  id: string
  shortcut: string
  title: string
  body: string
  queue_id: string | null
  queue_name?: string
  active: boolean
  updated_at: string
}

export interface QuickReplyWrite {
  shortcut?: string
  title?: string
  body?: string
  queue_id?: string | null
  active?: boolean
}

/** Valores que o cliente já tem carregados. Uma variável sem valor fica como está no texto (nunca se inventa um nome). */
export interface QuickReplyVars {
  nome_cliente?: string
  nome_agente?: string
}

export const QUICK_REPLY_VARIABLES: { key: keyof QuickReplyVars; label: string }[] = [
  { key: 'nome_cliente', label: 'nome do cliente' },
  { key: 'nome_agente', label: 'seu nome' },
]

export const SHORTCUT_PATTERN = /^[a-z0-9][a-z0-9_-]{0,31}$/

/** O mesmo que o servidor faz: sem a barra inicial, minúsculas. */
export function normalizeShortcut(raw: string): string {
  return raw.trim().replace(/^\//, '').toLowerCase()
}

export function applyVariables(body: string, vars: QuickReplyVars = {}): string {
  return body.replace(/\{(nome_cliente|nome_agente)\}/g, (whole, key: keyof QuickReplyVars) => {
    const v = vars[key]?.trim()
    return v ? v : whole
  })
}

/**
 * O "/atalho" que está sendo digitado na posição do cursor: começa no início do texto ou depois de um espaço/quebra de linha e vai até o cursor sem espaço.
 * Devolve o termo (sem a barra) e onde ele começa, ou null.
 */
export function slashQuery(text: string, caret: number): { query: string; start: number } | null {
  const before = text.slice(0, caret)
  const m = /(^|\s)\/([^\s/]*)$/.exec(before)
  if (!m) return null
  const start = before.length - m[2].length - 1
  return { query: m[2], start }
}

/** Atalho que começa com o termo primeiro, depois atalho/título/corpo que contém o termo. Sem acento e sem caixa. */
export function filterQuickReplies(items: QuickReply[], query: string, limit = 8): QuickReply[] {
  const fold = (s: string) => s.normalize('NFD').replace(/[̀-ͯ]/g, '').toLowerCase()
  const q = fold(query)
  if (!q) return items.slice(0, limit)
  const starts: QuickReply[] = []
  const contains: QuickReply[] = []
  for (const it of items) {
    if (fold(it.shortcut).startsWith(q)) starts.push(it)
    else if (fold(it.shortcut).includes(q) || fold(it.title).includes(q) || fold(it.body).includes(q)) contains.push(it)
  }
  return [...starts, ...contains].slice(0, limit)
}

async function call<T>(fn: () => Promise<{ data: T }>): Promise<T> {
  try {
    return (await fn()).data
  } catch (err) {
    if (isUnauthorized(err)) handleUnauthorized()
    throw err
  }
}

export const quickRepliesAPI = {
  /** Para o composer: as da empresa e as da fila da conversa (sem fila: só as da empresa). No Hub, a instância atendida vai no target. */
  forConversation: (queueId: string | undefined, target?: DelegatedTarget) =>
    call<{ items: QuickReply[] }>(() =>
      axios.get(`${tenantBase(target)}/quick-replies`, { params: { queue_id: queueId || 'none' }, headers: scopedHeaders(target) }),
    ).then((r) => r.items ?? []),
  /** Para a gestão: todas, inclusive as desativadas. */
  listAll: () =>
    call<{ items: QuickReply[] }>(() => axios.get(`${tenantBase()}/quick-replies`, { params: { include_inactive: true }, headers: authHeaders() })).then(
      (r) => r.items ?? [],
    ),
  create: (body: QuickReplyWrite) => call<QuickReply>(() => axios.post(`${tenantBase()}/quick-replies`, body, { headers: authHeaders() })),
  update: (id: string, patch: QuickReplyWrite) =>
    call<QuickReply>(() => axios.patch(`${tenantBase()}/quick-replies/${encodeURIComponent(id)}`, patch, { headers: authHeaders() })),
}

export function quickReplyErrorMessage(err: unknown): string {
  const status = (err as { response?: { status?: number } })?.response?.status
  if (status === 409) return 'Já existe uma resposta com este atalho neste escopo. Escolha outro atalho.'
  if (status === 403) return 'Somente administradores podem alterar as respostas rápidas.'
  if (status === 400) return 'Confira os campos: atalho com letras, números, - ou _; título até 80 e texto até 4000 caracteres.'
  if (status === 404) return 'Esta resposta não existe mais. Recarregue a página.'
  return 'Não foi possível salvar. Tente novamente.'
}
