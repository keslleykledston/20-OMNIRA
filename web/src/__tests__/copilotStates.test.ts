import { describe, expect, it } from 'vitest';
import { copilotFailureMessage, copilotProposalStateLabel } from '../lib/copilotStates';

describe('Copilot state labels', () => {
  it('maps backend refusal and operational failure codes to safe Portuguese guidance', () => {
    expect(copilotFailureMessage({ code: 'attendance_not_assumed' })).toContain('Assuma o atendimento');
    expect(copilotFailureMessage({ code: 'uncertain' })).toContain('Não repita: confira no CRM');
    expect(copilotFailureMessage({ code: 'media_too_large' })).toContain('excede o limite');
    expect(copilotFailureMessage({ status: 403 })).toContain('Sem permissão');
  });

  it('does not expose unknown backend state strings', () => {
    expect(copilotProposalStateLabel('new_internal_state')).toBe('Estado da proposta não reconhecido.');
    expect(copilotProposalStateLabel('failed')).not.toBe('failed');
  });
});
