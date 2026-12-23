import React, { useEffect, useMemo, useRef, useState } from 'react';
import clsx from 'clsx';
import { EMOJI_CATEGORIES, loadEmoji, recentEmoji, rememberEmoji, searchEmoji, type Emoji, type EmojiCategory, type EmojiSet } from '../../lib/emoji';

const COLUMNS = 8;

interface EmojiPickerProps {
  onPick: (emoji: string) => void;
  /** Closes and gives the focus back to the text. */
  onClose: () => void;
}

/** Emoji panel over the composer: recents, categories and search. By mouse it stays open for the next one; by keyboard, picking closes it. */
export default function EmojiPicker({ onPick, onClose }: EmojiPickerProps) {
  const [set, setSet] = useState<EmojiSet | null>(null);
  const [failed, setFailed] = useState(false);
  // read once: the row must not reorder under the cursor while the person picks
  const [recent] = useState(recentEmoji);
  const [tab, setTab] = useState<EmojiCategory | 'recent'>(recent.length ? 'recent' : 'people');
  const [query, setQuery] = useState('');
  const gridRef = useRef<HTMLDivElement>(null);

  useEffect(() => {
    let alive = true;
    loadEmoji().then(
      (loaded) => alive && setSet(loaded),
      () => alive && setFailed(true)
    );
    return () => {
      alive = false;
    };
  }, []);

  const searching = query.trim() !== '';
  const shown = useMemo<Emoji[]>(() => {
    if (!set) return [];
    if (searching) return searchEmoji(set, query);
    if (tab !== 'recent') return set[tab];
    const all = new Map(EMOJI_CATEGORIES.flatMap((c) => set[c.id]).map((e) => [e.char, e]));
    return recent.flatMap((char) => all.get(char) ?? []);
  }, [set, searching, query, tab, recent]);

  useEffect(() => {
    if (gridRef.current) gridRef.current.scrollTop = 0;
  }, [tab, query]);

  const pick = (char: string, byKeyboard: boolean) => {
    rememberEmoji(char);
    onPick(char);
    if (byKeyboard) onClose();
  };

  const focusAt = (index: number) => gridRef.current?.querySelectorAll('button')[index]?.focus();

  const onGridKeyDown = (e: React.KeyboardEvent, index: number) => {
    const step = { ArrowRight: 1, ArrowLeft: -1, ArrowDown: COLUMNS, ArrowUp: -COLUMNS }[e.key];
    if (!step) return;
    e.preventDefault();
    focusAt(Math.max(0, Math.min(shown.length - 1, index + step)));
  };

  const tabs = [...(recent.length ? [{ id: 'recent' as const, label: 'Recentes', icon: '🕘' }] : []), ...EMOJI_CATEGORIES];
  const heading = searching ? 'Resultados' : tabs.find((t) => t.id === tab)!.label;

  return (
    <div
      role="dialog"
      aria-label="Escolher emoji"
      onKeyDown={(e) => {
        if (e.key !== 'Escape') return;
        e.preventDefault();
        e.stopPropagation();
        onClose();
      }}
      className="absolute bottom-full left-0 z-20 mb-1 w-80 max-w-full rounded-lg border border-border-subtle bg-surface p-2 shadow-md"
    >
      <div className="mb-1 flex justify-between">
        {tabs.map((t) => (
          <button
            key={t.id}
            type="button"
            aria-label={t.label}
            title={t.label}
            aria-pressed={!searching && tab === t.id}
            onClick={() => {
              setTab(t.id);
              setQuery('');
            }}
            className={clsx('flex h-8 w-8 items-center justify-center rounded-control text-base', !searching && tab === t.id ? 'bg-accent-primary-soft' : 'hover:bg-surface-hover')}
          >
            {t.icon}
          </button>
        ))}
      </div>
      <input
        autoFocus
        type="search"
        value={query}
        onChange={(e) => setQuery(e.target.value)}
        onKeyDown={(e) => {
          if (e.key === 'ArrowDown') {
            e.preventDefault();
            focusAt(0);
          } else if (e.key === 'Enter') {
            e.preventDefault();
            if (searching && shown[0]) pick(shown[0].char, true);
          }
        }}
        aria-label="Buscar emoji"
        placeholder="Buscar emoji"
        className="mb-1 w-full rounded-control border border-border-subtle bg-surface-muted px-2 py-1.5 text-sm text-text-primary placeholder:text-text-tertiary focus:outline-none focus-visible:ring-2 focus-visible:ring-accent-primary"
      />
      <p className="px-1 py-1 text-[11px] text-text-tertiary">{heading}</p>
      <div ref={gridRef} className="grid h-52 auto-rows-min grid-cols-8 overflow-y-auto">
        {shown.map((e, i) => (
          <button
            key={e.char}
            type="button"
            tabIndex={i === 0 ? 0 : -1}
            aria-label={e.name}
            title={e.name}
            onKeyDown={(event) => onGridKeyDown(event, i)}
            // detail is 0 when the click came from Enter or Space
            onClick={(event) => pick(e.char, event.detail === 0)}
            className="flex aspect-square items-center justify-center rounded-control text-xl hover:bg-surface-hover focus:outline-none focus-visible:ring-2 focus-visible:ring-inset focus-visible:ring-accent-primary"
          >
            {e.char}
          </button>
        ))}
        {!shown.length && (
          <p role="status" className="col-span-8 p-3 text-center text-xs text-text-tertiary">
            {failed ? 'Não foi possível carregar os emojis. Feche e abra de novo.' : set ? 'Nenhum emoji encontrado.' : 'Carregando…'}
          </p>
        )}
      </div>
    </div>
  );
}
