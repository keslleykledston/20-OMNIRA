import { cleanup, render, screen } from '@testing-library/react';
import { afterEach, describe, expect, it, vi } from 'vitest';
import StructuredBlocks from '../components/copilot/StructuredBlocks';

afterEach(cleanup);

describe('StructuredBlocks', () => {
  it('ignores unknown and malformed blocks', () => {
    render(<StructuredBlocks blocks={[{ type: 'future', html: '<b>bad</b>' }, { type: 'summary', text: 12 }]} />);
    expect(screen.queryByText(/bad/)).not.toBeInTheDocument();
    expect(document.querySelector('b')).toBeNull();
  });

  it('renders strings as text, never as injected HTML', () => {
    const dangerous = '<img src=x onerror=alert(1)>';
    const onCopy = vi.fn();
    render(<StructuredBlocks blocks={[{ type: 'summary', text: dangerous }, { type: 'suggestion', text: 'Resposta pronta' }]} onCopySuggestion={onCopy} />);
    expect(screen.getByText(dangerous)).toBeInTheDocument();
    expect(document.querySelector('img')).toBeNull();
    screen.getByRole('button', { name: 'Copiar para o compositor' }).click();
    expect(onCopy).toHaveBeenCalledWith('Resposta pronta');
  });

  it('uses Portuguese labels for evidence trust and media uncertainty', () => {
    render(<StructuredBlocks blocks={[
      { type: 'evidence', label: 'Origem', source: { kind: 'summary', ref: 's1' }, trust: 'inference' },
      { type: 'media_analysis', kind: 'audio', summary: 'Resumo', uncertainty: 'partial' },
    ]} />);
    expect(screen.getByText(/Inferência/)).toBeInTheDocument();
    expect(screen.getByText('Análise de áudio: Resumo')).toBeInTheDocument();
    expect(screen.getByText('Análise parcial')).toBeInTheDocument();
  });
});
