import axios from 'axios';
import { fold } from './commandPalette';
import { API_BASE } from './config';
import { authHeaders, getTenantId, handleUnauthorized, isUnauthorized } from './session';
import { scopedHeaders, tenantBase, type DelegatedTarget } from './acting';

// Mirrors ContactItem in internal/contacts/adapters/http.go. The API
// deliberately omits tenant_id: the session already establishes the tenant.
// Who the contact is for the business (ADR-0014); distinct from `status`, the record lifecycle.
// ADR-0018: K3G staff are Users, never contacts — there is no "agent" kind. A new contact is "unclassified".
export type ContactKind = 'unclassified' | 'customer' | 'internal' | 'other' | 'spam';

export const CONTACT_KIND_LABEL: Record<ContactKind, string> = {
  unclassified: 'Não classificado',
  customer: 'Cliente',
  internal: 'Interno',
  other: 'Outros',
  spam: 'Spam',
};

// "Interno" is an external person an operator declared internal (ADR-0018 addendum): the team on a personal number, a partner
// or a supplier. It is NOT a staff user and grants nothing: it only switches customer automation (bot, ticket, SLA) off.
export type InternalRole = 'team' | 'partner' | 'supplier';

export const INTERNAL_ROLE_LABEL: Record<InternalRole, string> = {
  team: 'Equipe',
  partner: 'Parceiro',
  supplier: 'Fornecedor',
};

export const INTERNAL_ROLES: InternalRole[] = ['team', 'partner', 'supplier'];

/** "Interno · Fornecedor" for an internal contact, the plain label for every other kind. */
export function contactKindLabel(kind: ContactKind, role?: InternalRole | null): string {
  if (kind === 'internal' && role) return `${CONTACT_KIND_LABEL.internal} · ${INTERNAL_ROLE_LABEL[role]}`;
  return CONTACT_KIND_LABEL[kind];
}

export type RelationshipType =
  | 'employee'
  | 'owner'
  | 'technical_contact'
  | 'billing_contact'
  | 'administrative_contact'
  | 'representative'
  | 'contractor'
  | 'other';

export const RELATIONSHIP_LABEL: Record<RelationshipType, string> = {
  employee: 'Funcionário',
  owner: 'Proprietário',
  technical_contact: 'Contato técnico',
  billing_contact: 'Financeiro',
  administrative_contact: 'Administrativo',
  representative: 'Representante',
  contractor: 'Prestador',
  other: 'Outro vínculo',
};

// Mirrors linkDTO / classificationView in internal/contacts/adapters/classification_http.go.
export interface ContactAccountLink {
  id: string;
  account_id: string;
  account_name: string;
  relationship_type: RelationshipType;
  status: 'active' | 'ended';
  primary: boolean;
  source: string;
  created_at: string;
  ended_at?: string;
}

export interface ContactClassification {
  kind: ContactKind;
  internal_role?: InternalRole | null;
  classification_source: string | null;
  classified_at: string | null;
  accounts: ContactAccountLink[];
}

// One company the contact belongs to: a company of the tenant's directory (revalidated by the server, which never
// trusts the name/CNPJ shown here) OR an account that already exists locally. Exactly one of the two ids.
export interface AccountRef {
  account_id?: string;
  directory_company_id?: string;
  // Set when the company came from a suggestion: the server re-checks it belongs to THIS contact and company.
  evidence_id?: string;
  relationship_type?: RelationshipType;
  primary?: boolean;
}

// A company that integration evidence (a validated ticket selection) associated with the contact. Only a SUGGESTION:
// it never classifies or links anything until a person accepts it.
export interface CompanySuggestion {
  evidence_id: string;
  external_company_id: string;
  connection_id: string;
  source: string;
  first_verified_at: string;
  last_verified_at: string;
  account_id?: string;
  account_name?: string;
  already_linked: boolean;
}

export interface DirectoryCompany {
  id: string;
  name: string;
  cnpj?: string;
}

// Finds a company by the name the operator knows: every typed word must appear in it, in any order, without regard to case, accents or punctuation
// ("Áquila" finds "AQUILA TELECOM"). A CNPJ matches with or without its punctuation.
export function companyMatches(company: DirectoryCompany, query: string): boolean {
  const words = (s: string) => fold(s).split(/[^a-z0-9]+/).filter(Boolean);
  const typed = words(query);
  if (typed.length === 0) return true;
  const name = words(company.name).join(' ');
  if (typed.every((w) => name.includes(w))) return true;
  const digits = /[a-z]/i.test(query) ? '' : query.replace(/\D/g, '');
  return digits !== '' && (company.cnpj ?? '').replace(/\D/g, '').includes(digits);
}

export interface CustomerAccount {
  id: string;
  name: string;
  account_type: string;
  status: string;
}

export interface ContactFilters {
  q?: string;
  status?: 'active' | 'blocked' | 'archived';
  kind?: ContactKind;
}

export interface Contact {
  id: string;
  // The PRINCIPAL name: the team's alias when there is one, else the name declared on WhatsApp.
  display_name: string;
  // null = no alias (the WhatsApp name is used); clearing it falls back on its own.
  alias?: string | null;
  // What the person declared on WhatsApp, kept current from their messages; shown smaller below the principal name.
  whatsapp_name?: string;
  phone_e164: string;
  email: string;
  status: 'active' | 'blocked' | 'archived';
  kind: ContactKind;
  // Present while kind is internal (team | partner | supplier), else null.
  internal_role?: InternalRole | null;
  created_at: string;
  updated_at: string;
  // Derived read-only facts (CONTACT.360-A), always present in API responses.
  last_interaction_at: string | null;
  channels: string[];
  open_conversation_count: number;
}

// Unified people directory (ADR-0018): external contacts and internal staff side by side, DISCRIMINATED by subject_type.
// Staff are never classified: they have no `kind`, and access is managed in the Team screen.
export type PeopleView = 'all' | 'customers' | 'others' | 'unclassified' | 'spam' | 'internal';

export interface PersonContact extends Contact {
  subject_type: 'contact';
  account_count: number;
  primary_account_name?: string;
}

export interface PersonInternalUser {
  subject_type: 'internal_user';
  id: string;
  display_name: string;
  email: string;
  status: 'active' | 'inactive';
  role_key: string;
  role_name: string;
  manage_path: string;
  updated_at: string;
}

export type Person = PersonContact | PersonInternalUser;

export interface PeopleFilters {
  view?: PeopleView;
  q?: string;
  status?: 'active' | 'blocked' | 'archived' | 'inactive';
  // Default order is newest activity first; `name:asc|desc` orders by the shown name.
  sort?: 'name:asc' | 'name:desc';
}

export interface ContactLastMessage {
  direction: 'inbound' | 'outbound';
  message_type: 'text' | 'image' | 'video' | 'audio' | 'document' | 'sticker';
  body_preview: string;
  created_at: string;
}

// Mirrors ContactConversationItem in internal/contacts/adapters/contact360.go.
export interface ContactConversation {
  id: string;
  status: string;
  title: string;
  channel: string | null;
  provider: string | null;
  assigned_to_user_id: string | null;
  message_count: number;
  last_message: ContactLastMessage | null;
  created_at: string;
  updated_at: string;
}

// Mirrors ContactTicketItem. Requires ticket.read: the API answers 403 without it.
export interface ContactTicket {
  id: string;
  conversation_id: string;
  subject: string;
  status: 'open' | 'in_progress' | 'waiting' | 'resolved' | 'closed';
  priority: 'critical' | 'high' | 'medium' | 'low';
  assigned_to: string | null;
  provider: string | null;
  external_ticket_id: string | null;
  external_status_label: string | null;
  // The OMNIRA account the ticket targets (ADR-0018); absent for tickets that predate accounts.
  customer_account_id?: string;
  customer_account_name?: string;
  created_at: string;
  updated_at: string;
}

export interface Page<T> {
  items: T[];
  has_more: boolean;
  next_cursor?: string;
  count: number;
  limit: number;
  // How many match the filters in all pages (the people directory sends it).
  total?: number;
}

export interface ContactPage {
  items: Contact[];
  has_more: boolean;
  next_cursor?: string;
  count: number;
  limit: number;
}

// `target` is the instance a Hub agent works on from the unified inbox (see lib/acting.ts); without it the session's own company.
const contactsBase = (target?: DelegatedTarget) => `${tenantBase(target)}/contacts`;

async function call<T>(fn: () => Promise<{ data: T }>): Promise<T> {
  try {
    return (await fn()).data;
  } catch (err) {
    if (isUnauthorized(err)) handleUnauthorized();
    throw err;
  }
}

export const contactsAPI = {
  list: (cursor?: string, limit?: number, filters: ContactFilters = {}) =>
    call<ContactPage>(() =>
      axios.get(contactsBase(), {
        headers: authHeaders(),
        params: {
          ...(cursor ? { cursor } : {}),
          ...(limit ? { limit } : {}),
          ...(filters.q ? { q: filters.q } : {}),
          ...(filters.status ? { status: filters.status } : {}),
          ...(filters.kind ? { kind: filters.kind } : {}),
        },
      }),
    ),
  // Any attending role may classify (conversation.claim); spam is never deleted, it has its own Inbox.
  setKind: (id: string, kind: ContactKind) =>
    call<Contact>(() => axios.patch(`${contactsBase()}/${id}`, { kind }, { headers: authHeaders() })),
  get: (id: string, target?: DelegatedTarget) =>
    call<Contact>(() => axios.get(`${contactsBase(target)}/${id}`, { headers: scopedHeaders(target) })),
  conversations: (id: string, cursor?: string, limit?: number) =>
    call<Page<ContactConversation>>(() =>
      axios.get(`${contactsBase()}/${id}/conversations`, {
        headers: authHeaders(),
        params: { ...(cursor ? { cursor } : {}), ...(limit ? { limit } : {}) },
      }),
    ),
  tickets: (id: string, cursor?: string, limit?: number) =>
    call<Page<ContactTicket>>(() =>
      axios.get(`${contactsBase()}/${id}/tickets`, {
        headers: authHeaders(),
        params: { ...(cursor ? { cursor } : {}), ...(limit ? { limit } : {}) },
      }),
    ),
};

export interface ContactNote {
  id: string;
  body: string;
  author_user_id: string | null;
  author_name: string;
  created_at: string;
  updated_at: string;
  // The caller wrote it: only the author edits or removes a note.
  mine: boolean;
}

export const contactEditAPI = {
  // Alias (the team's name for the contact; empty clears it) and e-mail. The phone is the identity and is never edited.
  update: (id: string, body: { alias?: string; email?: string }, target?: DelegatedTarget) =>
    call<Contact>(() => axios.put(`${contactsBase(target)}/${id}/details`, body, { headers: scopedHeaders(target) })),
  notes: (id: string, target?: DelegatedTarget) =>
    call<{ items: ContactNote[] }>(() => axios.get(`${contactsBase(target)}/${id}/notes`, { headers: scopedHeaders(target) })).then((d) => d.items ?? []),
  addNote: (id: string, body: string, target?: DelegatedTarget) => call<ContactNote>(() => axios.post(`${contactsBase(target)}/${id}/notes`, { body }, { headers: scopedHeaders(target) })),
  editNote: (id: string, noteId: string, body: string, target?: DelegatedTarget) =>
    call<ContactNote>(() => axios.put(`${contactsBase(target)}/${id}/notes/${noteId}`, { body }, { headers: scopedHeaders(target) })),
  deleteNote: (id: string, noteId: string, target?: DelegatedTarget) => call<unknown>(() => axios.delete(`${contactsBase(target)}/${id}/notes/${noteId}`, { headers: scopedHeaders(target) })),
};

export function contactEditErrorMessage(err: any): string {
  switch (err?.response?.status) {
    case 403:
      return 'Você não tem permissão para editar contatos.';
    case 404:
      return 'Contato ou anotação não encontrados (só quem escreveu a anotação pode alterá-la).';
    case 422:
      return 'Confira os dados: o apelido tem até 200 caracteres e o e-mail precisa ser válido.';
    default:
      return 'Não foi possível salvar. Tente novamente.';
  }
}

export const peopleAPI = {
  list: (cursor?: string, limit?: number, filters: PeopleFilters = {}) =>
    call<Page<Person>>(() =>
      axios.get(`${API_BASE}/tenants/${getTenantId()}/people`, {
        headers: authHeaders(),
        params: {
          ...(cursor ? { cursor } : {}),
          ...(limit ? { limit } : {}),
          ...(filters.view && filters.view !== 'all' ? { view: filters.view } : {}),
          ...(filters.q ? { q: filters.q } : {}),
          ...(filters.status ? { status: filters.status } : {}),
          ...(filters.sort ? { sort: filters.sort } : {}),
        },
      }),
    ),
};

export const classificationAPI = {
  suggestions: (id: string, target?: DelegatedTarget) =>
    call<{ items: CompanySuggestion[] }>(() => axios.get(`${contactsBase(target)}/${id}/company-suggestions`, { headers: scopedHeaders(target) })),
  get: (id: string, target?: DelegatedTarget) =>
    call<ContactClassification>(() => axios.get(`${contactsBase(target)}/${id}/classification`, { headers: scopedHeaders(target) })),
  // Kind and companies change in ONE transaction on the server. `customer` needs at least one company (or `standalone: true`, a customer with no company: the server
  // makes a personal account in the contact's name; members only) and `internal` needs its `internal_role`.
  put: (id: string, body: { kind: ContactKind; accounts?: AccountRef[]; end_links?: boolean; internal_role?: InternalRole; standalone?: boolean }, target?: DelegatedTarget) =>
    call<ContactClassification>(() => axios.put(`${contactsBase(target)}/${id}/classification`, body, { headers: scopedHeaders(target) })),
  linkAccount: (id: string, ref: AccountRef, target?: DelegatedTarget) =>
    call<ContactAccountLink>(() => axios.post(`${contactsBase(target)}/${id}/accounts`, ref, { headers: scopedHeaders(target) })),
  // Soft end. The last company of a customer needs `reclassify_to` (other | unclassified).
  endLink: (id: string, linkId: string, reclassifyTo?: 'other' | 'unclassified', target?: DelegatedTarget) =>
    call<ContactClassification>(() =>
      axios.post(`${contactsBase(target)}/${id}/accounts/${linkId}/end`, reclassifyTo ? { reclassify_to: reclassifyTo } : {}, { headers: scopedHeaders(target) }),
    ),
  setPrimary: (id: string, linkId: string, target?: DelegatedTarget) =>
    call<ContactClassification>(() => axios.post(`${contactsBase(target)}/${id}/accounts/${linkId}/primary`, {}, { headers: scopedHeaders(target) })),
};

export const accountDirectoryAPI = {
  // The tenant's provider company directory (active companies only).
  directory: (target?: DelegatedTarget) =>
    call<{ items: DirectoryCompany[] }>(() => axios.get(`${tenantBase(target)}/crm/companies`, { headers: scopedHeaders(target) })),
  localAccounts: (q?: string, target?: DelegatedTarget) =>
    call<{ items: CustomerAccount[] }>(() =>
      axios.get(`${tenantBase(target)}/accounts`, { headers: scopedHeaders(target), params: { status: 'active', ...(q ? { q } : {}) } }),
    ),
};

export function contactErrorMessage(err: any, fallback = 'Não foi possível carregar os contatos'): string {
  switch (err?.response?.status) {
    case 403:
      return 'Você não tem acesso aos contatos deste tenant.';
    case 404:
      // A contact of another tenant is indistinguishable from one that does not
      // exist — both answer 404, by design.
      return 'Contato não encontrado.';
    default:
      return fallback;
  }
}

export function contactKindErrorMessage(err: any): string {
  switch (err?.response?.status) {
    case 403:
      return 'Você não tem permissão para classificar contatos.';
    case 404:
      return 'Contato não encontrado.';
    case 409:
      return 'Esta é a última empresa do cliente. Reclassifique o contato junto com a remoção.';
    case 422:
      return 'Um cliente precisa de pelo menos uma empresa vinculada (ativa e válida).';
    case 503:
      return 'O diretório de empresas não está disponível agora.';
    default:
      return 'Não foi possível salvar. Tente novamente.';
  }
}
