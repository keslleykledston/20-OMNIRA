import { useState } from 'react';
import { useQuery } from '@tanstack/react-query';
import { crmTicketsAPI } from '../lib/crmTickets';
import type { CRMContextCompany } from '../lib/tickets';
import { getTenantId } from '../lib/session';
import { Button } from './primitives';

const NOTE = 'm-0 mt-2 text-xs text-text-secondary';

// Every open ticket the group's client has in the CRM, whoever opened it. Read only and only when asked: each page is a request to the CRM.
export default function CompanyOpenTickets({ conversationId, companies }: { conversationId: string; companies: CRMContextCompany[] }) {
  const [open, setOpen] = useState(false);
  const [chosen, setChosen] = useState('');
  const [page, setPage] = useState(1);
  const company = companies.find((c) => c.external_id === chosen) ?? companies.find((c) => c.primary) ?? companies[0];

  const list = useQuery({
    queryKey: ['crm-open-tickets', getTenantId(), conversationId, company?.external_id, page],
    queryFn: () => crmTicketsAPI.list(conversationId, { company_id: company!.external_id, scope: 'active', page, page_size: 20 }),
    enabled: open && !!company,
    retry: false,
    staleTime: 60_000,
    refetchOnWindowFocus: false,
  });

  if (!company) return null;
  const data = list.data;

  return (
    <div>
      <button type="button" className="text-xs text-accent-primary hover:underline" aria-expanded={open} onClick={() => setOpen((v) => !v)}>
        Chamados abertos do cliente
      </button>
      {open && (
        <div className="mt-2 rounded-control border border-border-subtle bg-surface p-3" aria-label="Chamados abertos do cliente" role="region">
          {companies.length > 1 ? (
            <select
              className="w-full min-w-0 rounded-control border border-border-subtle bg-surface px-3 py-2 text-xs text-text-primary focus:outline-none focus-visible:ring-2 focus-visible:ring-accent-primary"
              aria-label="Cliente"
              value={company.external_id}
              onChange={(e) => { setChosen(e.target.value); setPage(1); }}
            >
              {companies.map((c) => <option key={c.external_id} value={c.external_id}>{c.name || c.external_id}</option>)}
            </select>
          ) : (
            <p className="m-0 truncate text-xs font-medium text-text-primary">{company.name || company.external_id}</p>
          )}
          {list.isLoading ? (
            <p className={NOTE} aria-busy="true">Consultando o CRM…</p>
          ) : !data || data.state !== 'ok' ? (
            <>
              <p className={NOTE}>Não foi possível consultar os chamados no CRM agora.</p>
              <Button size="sm" variant="tertiary" onClick={() => void list.refetch()}>Tentar de novo</Button>
            </>
          ) : (
            <>
              {data.items.length === 0 && <p className={NOTE}>Nenhum chamado aberto.</p>}
              <ul className="m-0 mt-2 list-none space-y-2 p-0">
                {data.items.map((t) => (
                  <li key={t.external_id} className="text-xs">
                    <p className="m-0 break-words text-text-primary"><span className="font-mono">{t.number}</span> · {t.title}</p>
                    <p className="m-0 text-text-secondary">{t.status_label}{t.assignee ? ` · ${t.assignee}` : ''}{t.linked ? ' · desta conversa' : ''}</p>
                  </li>
                ))}
              </ul>
              {(page > 1 || data.has_more) && (
                <div className="mt-2 flex gap-2">
                  <Button size="sm" variant="tertiary" disabled={page === 1} onClick={() => setPage((p) => p - 1)}>Anteriores</Button>
                  <Button size="sm" variant="tertiary" disabled={!data.has_more} onClick={() => setPage((p) => p + 1)}>Próximos</Button>
                </div>
              )}
            </>
          )}
        </div>
      )}
    </div>
  );
}
