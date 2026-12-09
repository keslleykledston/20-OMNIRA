import { candidateStamp } from '../lib/ticketFollowup';
import { Button } from './primitives';

// "Parece que este item do CRM é o seu": the CRM item that LOOKS like the uncertain follow-up / note. A resemblance (the same text, visibility and time window)
// does not prove identity, so it is shown as a candidate and ONLY the explicit click of a person confirms it ("Confirmo que é este": recorded with who and when).
// Nothing is confirmed or sent by showing it.

export function CrmProbableMatch({
  candidateAt,
  candidateChars,
  busy,
  onConfirm,
  noun = 'registro',
}: {
  candidateAt?: string;
  candidateChars?: number;
  busy: boolean;
  onConfirm: () => void;
  noun?: string;
}) {
  const when = candidateStamp(candidateAt);
  return (
    <div className="mt-2 rounded-control border border-border-subtle bg-surface p-2 text-text-primary" role="group" aria-label="Item provável no CRM" data-testid="probable-match">
      <p className="font-semibold">Parece que este item do CRM é o seu (provável, não comprovado)</p>
      <p className="mt-1 text-text-secondary">
        Um {noun} do chamado{when ? `, de ${when}` : ''}
        {typeof candidateChars === 'number' && candidateChars > 0 ? `, com texto de ${candidateChars} caracteres` : ''}, tem o mesmo texto e a mesma visibilidade. Isso não prova que é o seu: abra o
        chamado no CRM e confirme só se for.
      </p>
      <div className="mt-2 flex flex-wrap gap-2">
        <Button type="button" size="sm" disabled={busy} onClick={onConfirm}>
          Confirmo que é este
        </Button>
      </div>
    </div>
  );
}
