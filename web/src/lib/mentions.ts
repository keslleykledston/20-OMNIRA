/** Quem pode ser mencionado com "@" numa conversa de grupo: alguém que já escreveu no grupo, pelo nome que a equipe vê. */
export interface MentionCandidate {
  id: string
  name: string
}

/**
 * O "@nome" que está sendo digitado na posição do cursor: começa no início do texto ou depois de um espaço/quebra de linha e vai até o cursor sem espaço.
 * Devolve o termo (sem o arroba) e onde ele começa, ou null. Um e-mail ("a@b") não abre a lista.
 */
export function mentionQuery(text: string, caret: number): { query: string; start: number } | null {
  const before = text.slice(0, caret)
  const m = /(^|\s)@([^\s@]*)$/.exec(before)
  if (!m) return null
  const start = before.length - m[2].length - 1
  return { query: m[2], start }
}

/** Nome que começa com o termo primeiro, depois nome que contém o termo. Sem acento e sem caixa. */
export function filterMentions(items: MentionCandidate[], query: string, limit = 8): MentionCandidate[] {
  const fold = (s: string) => s.normalize('NFD').replace(/[̀-ͯ]/g, '').toLowerCase()
  const q = fold(query)
  if (!q) return items.slice(0, limit)
  const starts: MentionCandidate[] = []
  const contains: MentionCandidate[] = []
  for (const it of items) {
    const name = fold(it.name)
    if (name.startsWith(q)) starts.push(it)
    else if (name.includes(q)) contains.push(it)
  }
  return [...starts, ...contains].slice(0, limit)
}

/** Das pessoas escolhidas na lista, as que continuam no texto ("@Nome"): quem foi apagado do texto não é mencionado. */
export function mentionsInText(text: string, picked: MentionCandidate[]): MentionCandidate[] {
  const out: MentionCandidate[] = []
  for (const p of picked) {
    if (text.includes('@' + p.name) && !out.some((o) => o.id === p.id)) out.push(p)
  }
  return out
}
