import React, { useEffect, useMemo, useRef, useState } from 'react';
import { useMediaQuery } from '../../hooks/useMediaQuery';

export type WorkspaceCopilotSize = 'collapsed' | 'normal' | 'expanded';

interface Props {
  list: React.ReactNode;
  chat: React.ReactNode;
  copilot?: React.ReactNode;
  copilotVisible?: boolean;
  copilotSize: WorkspaceCopilotSize;
  onCopilotSizeChange: (size: WorkspaceCopilotSize) => void;
  /** The right area knows how to draw itself as a 44 px rail (the Copilot does). A plain details pane does not: it ignores the collapsed size and leaves the row when it does not fit. */
  collapsible?: boolean;
  /** Tells the page that the row is too narrow for the right area, so a pane that is not collapsible can open in a drawer. */
  onNarrowChange?: (narrow: boolean) => void;
  className?: string;
}

const WIDTH_KEY = 'omnira.copilot.width';
const MIN_WIDTH = 320;
const MAX_WIDTH = 560;
const LIST_COLUMN = 'clamp(260px, 23vw, 320px)';
const listWidth = () => Math.max(260, Math.min(320, window.innerWidth * 0.23)); // LIST_COLUMN in px
const clamp = (value: number) => Math.max(MIN_WIDTH, Math.min(MAX_WIDTH, value));

/** Shared responsive shell for the inbox and the Hub text inbox. */
export default function WorkspaceShell({ list, chat, copilot, copilotVisible = true, copilotSize, onCopilotSizeChange, collapsible = true, onNarrowChange, className = '' }: Props) {
  const desktop = useMediaQuery('(min-width: 1024px)', true);
  const rootRef = useRef<HTMLDivElement>(null);
  const dragRef = useRef<{ startX: number; width: number } | null>(null);
  const [available, setAvailable] = useState(0);
  const [width, setWidth] = useState(() => {
    const saved = Number(localStorage.getItem(WIDTH_KEY));
    return Number.isFinite(saved) && saved > 0 ? clamp(saved) : 360;
  });
  useEffect(() => {
    const node = rootRef.current;
    if (!node) return;
    if (typeof ResizeObserver === 'undefined') {
      const update = () => setAvailable(node.getBoundingClientRect().width);
      update();
      window.addEventListener('resize', update);
      return () => window.removeEventListener('resize', update);
    }
    const observer = new ResizeObserver(([entry]) => setAvailable(entry.contentRect.width));
    observer.observe(node);
    return () => observer.disconnect();
  }, []);
  // too narrow for four areas side by side: the Copilot keeps a 44 px rail in the row and, when the person expands it, floats ABOVE the right edge of the conversation (no backdrop,
  // the conversation stays visible and usable on its left; collapse brings it back to the rail). Never a modal: it does not darken or block anything.
  const narrow = available > 0 && available < 260 + 420 + 320 + 44;
  const columnVisible = copilotVisible && (collapsible || !narrow);
  const overlay = narrow && copilotSize !== 'collapsed';
  const effectiveSize: WorkspaceCopilotSize = !collapsible ? 'normal' : narrow ? 'collapsed' : copilotSize;
  const copilotWidth = effectiveSize === 'collapsed' ? 44 : Math.min(width, Math.max(MIN_WIDTH, available - listWidth() - 420));
  const overlayWidth = Math.max(MIN_WIDTH, Math.min(width, available - 96));
  // entering the narrow range starts with the rail (the conversation keeps the room); the person may then expand it over the conversation
  const wasNarrow = useRef(false);
  useEffect(() => {
    if (collapsible && narrow && !wasNarrow.current && desktop && copilotVisible && copilotSize !== 'collapsed') onCopilotSizeChange('collapsed');
    wasNarrow.current = narrow;
  }, [collapsible, narrow, desktop, copilotVisible, copilotSize, onCopilotSizeChange]);
  useEffect(() => { onNarrowChange?.(narrow); }, [narrow, onNarrowChange]);
  const columns = useMemo(() => `${LIST_COLUMN} minmax(420px, 1fr) ${copilotWidth}px`, [copilotWidth]);
  const commitWidth = (next: number) => {
    const value = clamp(next);
    setWidth(value);
    try { localStorage.setItem(WIDTH_KEY, String(value)); } catch { /* retain this session's width */ }
  };
  const resizeBy = (delta: number) => commitWidth(width + delta);
  const handleKeyDown = (event: React.KeyboardEvent<HTMLDivElement>) => {
    if (event.key === 'ArrowLeft') { event.preventDefault(); resizeBy(-16); }
    else if (event.key === 'ArrowRight') { event.preventDefault(); resizeBy(16); }
    else if (event.key === 'Home') { event.preventDefault(); commitWidth(MIN_WIDTH); }
    else if (event.key === 'End') { event.preventDefault(); commitWidth(MAX_WIDTH); }
  };
  const handlePointerDown = (event: React.PointerEvent<HTMLDivElement>) => {
    dragRef.current = { startX: event.clientX, width };
    event.currentTarget.setPointerCapture(event.pointerId);
  };
  const handlePointerMove = (event: React.PointerEvent<HTMLDivElement>) => {
    if (dragRef.current) commitWidth(dragRef.current.width + dragRef.current.startX - event.clientX);
  };

  return (
    <div ref={rootRef} className={`relative flex h-full min-h-0 min-w-0 overflow-hidden ${className}`}>
      {desktop ? (
        <div className="grid min-h-0 min-w-0 flex-1 grid-rows-[minmax(0,1fr)]" style={{ gridTemplateColumns: columnVisible ? columns : `${LIST_COLUMN} minmax(420px, 1fr)` }}>
          <div className="h-full min-h-0 min-w-0 overflow-hidden">{list}</div>
          <div className="h-full min-h-0 min-w-0 overflow-hidden">{chat}</div>
          {columnVisible && <>
            {effectiveSize !== 'collapsed' && <>
            <div
              role="separator"
              aria-label={collapsible ? 'Redimensionar painel do Copiloto' : 'Redimensionar painel de detalhes'}
              aria-orientation="vertical"
              aria-valuemin={MIN_WIDTH}
              aria-valuemax={MAX_WIDTH}
              aria-valuenow={copilotWidth}
              tabIndex={0}
              onKeyDown={handleKeyDown}
              onPointerDown={handlePointerDown}
              onPointerMove={handlePointerMove}
              onPointerUp={() => { dragRef.current = null; }}
              onPointerCancel={() => { dragRef.current = null; }}
              className="absolute z-10 hidden h-full w-2 -translate-x-1/2 cursor-col-resize touch-none bg-transparent outline-none hover:bg-accent-primary/20 focus-visible:bg-accent-primary/30 lg:block"
              style={{ left: `calc(100% - ${copilotWidth}px)` }}
            />
            </>}
            <div className={overlay ? 'absolute inset-y-0 right-0 z-20 h-full min-h-0 overflow-hidden border-l border-border-subtle shadow-xl' : `h-full min-h-0 min-w-0 overflow-hidden ${collapsible ? '' : 'border-l border-border-subtle'}`} style={overlay ? { width: overlayWidth } : undefined}>{copilot}</div>
          </>}
        </div>
      ) : <>
        <div className="flex min-h-0 min-w-0 flex-1 flex-col">{list}{chat}</div>
      </>}
    </div>
  );
}
