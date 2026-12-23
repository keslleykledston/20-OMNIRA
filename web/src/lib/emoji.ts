/** Emoji of the composer's picker. The names and search words come from emojibase-data 16.0.3 in pt (MIT), up to Unicode 15. */
export interface Emoji {
  char: string
  name: string
  words: string
}

export const EMOJI_CATEGORIES = [
  { id: 'people', label: 'Sorrisos e pessoas', icon: '😀' },
  { id: 'nature', label: 'Animais e natureza', icon: '🐻' },
  { id: 'food', label: 'Comidas e bebidas', icon: '🍔' },
  { id: 'activities', label: 'Atividades', icon: '⚽' },
  { id: 'travel', label: 'Viagens e lugares', icon: '🚗' },
  { id: 'objects', label: 'Objetos', icon: '💡' },
  { id: 'symbols', label: 'Símbolos', icon: '❤️' },
  { id: 'flags', label: 'Bandeiras', icon: '🏁' },
] as const

export type EmojiCategory = (typeof EMOJI_CATEGORIES)[number]['id']
export type EmojiSet = Record<EmojiCategory, Emoji[]>

const fold = (s: string) => s.normalize('NFD').replace(/[̀-ͯ]/g, '').toLowerCase()

/** The list is its own chunk: only who opens the picker downloads it. */
export async function loadEmoji(): Promise<EmojiSet> {
  const data = (await import('./emojiData.json')).default as Record<EmojiCategory, string[]>
  const parse = (line: string): Emoji => {
    const [char, name, tags] = line.split('|')
    return { char, name, words: ` ${fold(`${name} ${tags}`)}` }
  }
  return Object.fromEntries(EMOJI_CATEGORIES.map((c) => [c.id, data[c.id].map(parse)])) as EmojiSet
}

/** Every typed word starts some word of the emoji ("cora" finds "coração"); a match at the start of the name comes first. */
export function searchEmoji(set: EmojiSet, query: string, limit = 120): Emoji[] {
  const terms = fold(query).split(/\s+/).filter(Boolean)
  if (!terms.length) return []
  const found = EMOJI_CATEGORIES.flatMap((c) => set[c.id]).filter((e) => terms.every((t) => e.words.includes(` ${t}`)))
  const first = (e: Emoji) => (e.words.startsWith(` ${terms[0]}`) ? 0 : 1)
  return found.sort((a, b) => first(a) - first(b)).slice(0, limit)
}

const RECENT_KEY = 'omnira:emoji-recent'
const MAX_RECENT = 24

/** Kept in this browser only; without storage the picker just has no recents. */
export function recentEmoji(): string[] {
  try {
    const saved: unknown = JSON.parse(localStorage.getItem(RECENT_KEY) ?? '[]')
    return Array.isArray(saved) ? saved.filter((c): c is string => typeof c === 'string').slice(0, MAX_RECENT) : []
  } catch {
    return []
  }
}

export function rememberEmoji(char: string) {
  try {
    localStorage.setItem(RECENT_KEY, JSON.stringify([char, ...recentEmoji().filter((c) => c !== char)].slice(0, MAX_RECENT)))
  } catch {
    /* no storage */
  }
}
