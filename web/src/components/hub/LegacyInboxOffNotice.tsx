// What replaces the Hub's legacy text inbox when the server switched it off (OMNIRA_HUB_LEGACY_INBOX_ENABLED=false, advertised by GET /hubs as
// `legacy_inbox_enabled`): an instance reached only through the Hub WITHOUT the serving keys. No list, no request to the legacy routes.
// The Access panel (admin) is where the person's access is completed (docs/product/W5-W6-PARITY.md).
export const LEGACY_INBOX_OFF_MESSAGE = 'Seu acesso a esta empresa não inclui atendimento completo. Peça ao administrador na tela de Acessos.';

export default function LegacyInboxOffNotice() {
  return (
    <div role="status" className="flex h-full min-h-[12rem] items-center justify-center p-6">
      <div className="max-w-sm rounded-card border border-border-subtle bg-surface p-6 text-center shadow-md">
        <p className="text-sm text-text-secondary">{LEGACY_INBOX_OFF_MESSAGE}</p>
      </div>
    </div>
  );
}
