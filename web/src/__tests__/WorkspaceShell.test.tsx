import { useState } from 'react';
import { cleanup, fireEvent, render, screen } from '@testing-library/react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import WorkspaceShell, { type WorkspaceCopilotSize } from '../components/workspace/WorkspaceShell';

function Harness() {
  const [size, setSize] = useState<WorkspaceCopilotSize>('normal');
  return <WorkspaceShell list={<div>Lista</div>} chat={<div>Conversa</div>} copilotSize={size} onCopilotSizeChange={setSize} copilot={<div data-testid="copilot"><button onClick={() => setSize('collapsed')}>Recolher</button><button onClick={() => setSize('expanded')}>Expandir</button></div>} />;
}

beforeEach(() => {
  localStorage.clear();
  vi.stubGlobal('ResizeObserver', class {
    callback: ResizeObserverCallback;
    constructor(callback: ResizeObserverCallback) { this.callback = callback; }
    observe(target: Element) { this.callback([{ contentRect: { width: 1280 } } as ResizeObserverEntry], this as unknown as ResizeObserver); }
    disconnect() {}
    unobserve() {}
  });
  vi.stubGlobal('matchMedia', (query: string) => ({ matches: query.includes('min-width: 1024px'), addEventListener: () => {}, removeEventListener: () => {} }));
});
afterEach(() => { cleanup(); vi.unstubAllGlobals(); });

describe('WorkspaceShell', () => {
  it('shows Copilot as a non-modal desktop column', () => {
    render(<Harness />);
    expect(screen.getByText('Conversa')).toBeInTheDocument();
    expect(screen.getByTestId('copilot')).toBeInTheDocument();
    expect(screen.getByText('Lista').parentElement).toHaveClass('h-full');
    expect(screen.getByText('Conversa').parentElement).toHaveClass('h-full');
    expect(screen.getByTestId('copilot').parentElement).toHaveClass('h-full');
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument();
    expect(screen.getByRole('separator', { name: 'Redimensionar painel do Copiloto' })).toHaveAttribute('aria-orientation', 'vertical');
  });

  it('resizes by keyboard, persists width and supports collapse/expand', () => {
    render(<Harness />);
    const separator = screen.getByRole('separator', { name: 'Redimensionar painel do Copiloto' });
    expect(separator).toHaveAttribute('aria-valuenow', '360');
    fireEvent.keyDown(separator, { key: 'ArrowLeft' });
    expect(separator).toHaveAttribute('aria-valuenow', '344');
    expect(localStorage.getItem('omnira.copilot.width')).toBe('344');
    fireEvent.keyDown(separator, { key: 'End' });
    expect(separator).toHaveAttribute('aria-valuenow', '560');
    fireEvent.click(screen.getByRole('button', { name: 'Recolher' }));
    expect(screen.queryByRole('separator')).not.toBeInTheDocument();
    fireEvent.click(screen.getByRole('button', { name: 'Expandir' }));
    expect(screen.getByRole('separator')).toHaveAttribute('aria-valuenow', '560');
  });

  it('in a narrow desktop row it starts as the rail and, expanded, floats over the conversation without a backdrop or a dialog', () => {
    vi.stubGlobal('ResizeObserver', class {
      callback: ResizeObserverCallback;
      constructor(callback: ResizeObserverCallback) { this.callback = callback; }
      observe() { this.callback([{ contentRect: { width: 900 } } as ResizeObserverEntry], this as unknown as ResizeObserver); }
      disconnect() {}
      unobserve() {}
    });
    const sizes: WorkspaceCopilotSize[] = [];
    function Narrow() {
      const [size, setSize] = useState<WorkspaceCopilotSize>('normal');
      sizes.push(size);
      return <WorkspaceShell list={<div>Lista</div>} chat={<div>Conversa</div>} copilotSize={size} onCopilotSizeChange={setSize} copilot={<div data-testid="copilot"><button onClick={() => setSize('normal')}>Abrir</button></div>} />;
    }
    render(<Narrow />);
    expect(sizes).toContain('collapsed'); // entering the narrow range starts with the rail
    expect(screen.getByTestId('copilot').parentElement?.className).not.toContain('absolute');
    fireEvent.click(screen.getByText('Abrir'));
    expect(screen.getByTestId('copilot').parentElement?.className).toContain('absolute'); // expanded: over the conversation
    expect(screen.getByText('Conversa')).toBeInTheDocument(); // the conversation is still there, usable
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument();
  });

  describe('with a plain details pane (not collapsible)', () => {
    const stubWidth = (width: number) => vi.stubGlobal('ResizeObserver', class {
      callback: ResizeObserverCallback;
      constructor(callback: ResizeObserverCallback) { this.callback = callback; }
      observe() { this.callback([{ contentRect: { width } } as ResizeObserverEntry], this as unknown as ResizeObserver); }
      disconnect() {}
      unobserve() {}
    });
    const plain = (size: WorkspaceCopilotSize, onSize = vi.fn(), onNarrow = vi.fn()) => {
      render(<WorkspaceShell collapsible={false} onNarrowChange={onNarrow} list={<div>Lista</div>} chat={<div>Conversa</div>} copilotSize={size} onCopilotSizeChange={onSize} copilot={<div data-testid="details" />} />);
      return { onSize, onNarrow };
    };

    it('ignores a collapsed size remembered from the Copilot: the pane keeps a readable width', () => {
      plain('collapsed');
      expect(screen.getByRole('separator', { name: 'Redimensionar painel de detalhes' })).toHaveAttribute('aria-valuenow', '360');
      expect(screen.getByTestId('details').parentElement?.parentElement?.style.gridTemplateColumns).toContain('360px');
    });

    it('leaves a narrow row, tells the page and does not store the collapsed size', () => {
      stubWidth(900);
      const { onSize, onNarrow } = plain('normal');
      expect(screen.queryByTestId('details')).not.toBeInTheDocument();
      expect(screen.getByText('Conversa')).toBeInTheDocument();
      expect(onNarrow).toHaveBeenLastCalledWith(true);
      expect(onSize).not.toHaveBeenCalled();
    });
  });
});
