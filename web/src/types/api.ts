// M05.1 - M05.2: Inbox API types (REST + SSE)

export interface ConversationParticipant {
  id: string;
  user_id: string;
  role: 'ASSIGNEE' | 'INVITED' | 'CO_ATTENDEE';
  joined_at?: string;
  left_at?: string;
}

export interface ConversationItem {
  id: string;
  contact_name: string; // the PRINCIPAL name: the team's alias, else the name declared on WhatsApp
  // What the person declared on WhatsApp; shown smaller below contact_name when it differs.
  contact_whatsapp_name?: string;
  contact_phone: string;
  status: 'active' | 'open' | 'closed' | 'pending'; // the API sends 'open' for a live attendance
  created_at?: string;
  updated_at: string;
  assigned_to_user_id?: string;
  // ADR-0048: who holds the conversation, typed. Absent while free. An external application is named by kind only (never its operator).
  control?: { kind: 'tenant_user' | 'hub_user' | 'crm_application' | 'crm_agent_verified'; origin?: string; version: number; since?: string };
  // Owner's display name (single read and list rows).
  assigned_to_name?: string;
  // Single-conversation read only (absent in list items).
  message_count?: number;
  // List only: last real message, for ordering/preview, and when the customer started waiting.
  last_message_at?: string;
  last_message_direction?: 'inbound' | 'outbound';
  last_message_type?: string;
  last_message_preview?: string;
  waiting_since?: string;
  queue_id?: string;
  // the queue's name (list rows), so a row of "Todas as operações" says where the conversation is
  queue_name?: string;
  crm_contact_id?: string;
  contact_id?: string;
  channel_connection_id?: string;
  ticket_status?: string;
  ticket_priority?: string;
  // Classification of the conversation's contact (ADR-0014).
  contact_kind?: 'unclassified' | 'customer' | 'internal' | 'other' | 'spam' | '';
  // team | partner | supplier, present when contact_kind is internal (ADR-0018 addendum).
  contact_internal_role?: 'team' | 'partner' | 'supplier';
  // ADR-0018: what the conversation is, derived from who takes part. There is no "mixed" kind.
  conversation_kind?: 'internal' | 'customer_service' | 'external_other' | 'unclassified' | 'group';
  // ADR-0062: a WhatsApp group's conversation (conversation_kind 'group'): the group and its client, no contact.
  wa_group_id?: string;
  group_name?: string;
  group_account_id?: string;
  group_account_name?: string;
  has_unclassified_participants?: boolean;
  // Set INSTEAD of contact_id for a conversation with a verified staff member (staff are never contacts).
  internal_user_id?: string;
  participants?: ConversationParticipant[];
  // Group operations F3: what the server allows here. Absent with the company's switches off or on an old backend: then the screen behaves as before.
  capabilities?: ConversationCapabilities;
  // List only, only while the company's inbox_group_views is ON: inbound messages the CALLER has not read here, capped at 99.
  unread_count?: number;
  unread_capped?: boolean;
  // F8/B2: the team's open reply obligations of a group (capped at 99 by the server); only while the company's group_reply_obligations switch is ON, absent otherwise (never a false 0).
  open_reply_obligations?: number;
  // F8: with group_by=community only; display only.
  communities?: CommunityRef[];
}

export interface CommunityRef {
  id: string;
  name: string;
  classification: 'primary' | 'secondary';
}

// GET /inbox/communities/summary (F8): distinct open group conversations. total_* are NOT the sum of the lines (a group may sit in two communities).
export interface InboxCommunitiesSummaryLine {
  community_id: string | null; // null on the "without community" line
  name: string; // empty on the "without community" line
  color?: string;
  icon?: string;
  groups: number;
  unread_groups: number;
  open_obligation_groups: number;
  last_activity_at: string | null;
}

export interface InboxCommunitiesSummary {
  unit: 'distinct_group_conversations';
  scope: string;
  total_groups: number;
  total_unread_groups: number;
  total_open_obligation_groups: number;
  groups_in_more_than_one_community: number;
  communities: InboxCommunitiesSummaryLine[];
  without_community: InboxCommunitiesSummaryLine;
}

export interface ConversationCapabilities {
  can_claim: boolean;
  can_transfer: boolean;
  can_finalize: boolean;
  session_lifecycle: boolean;
  can_triage: boolean;
  erp_enabled: boolean;
}

export interface InboxViewCounts {
  unread_conversations: number;
  open_reply_obligation_groups: number;
}

// GET /inbox/counts: distinct conversations per tab, computed by the server (never summed or recomputed here).
export interface InboxCounts {
  unit: 'distinct_conversations';
  scope: string;
  features: { unread: boolean; reply_obligations: boolean };
  views: { all: InboxViewCounts; private: InboxViewCounts; group: InboxViewCounts };
}

export interface ReplyObligation {
  id: string;
  conversation_id: string;
  origin_message_id?: string;
  service_case_id?: string;
  topic_thread_id?: string;
  status: 'open' | 'resolved' | 'dismissed';
  note?: string;
  assigned_user_id?: string;
  created_by_user_id?: string;
  closed_by_user_id?: string;
  closed_at?: string;
  reopen_count: number;
  version: number;
  created_at: string;
  updated_at: string;
}

export type MediaStatus = 'pending' | 'quarantined' | 'clean' | 'infected' | 'rejected' | 'source_gone' | 'failed';

export interface MessageItem {
  id: string;
  conversation_id: string;
  body: string;
  direction: 'inbound' | 'outbound';
  status: 'received' | 'queued' | 'sent' | 'delivered' | 'read' | 'failed' | 'pending' | 'uncertain';
  created_at: string;
  created_by?: string;
  message_type?: string; // 'text', 'image', 'document', etc.
  mime_type?: string; // 'image/jpeg', 'application/pdf', etc.
  size_bytes?: number; // Media file size in bytes
  media_status?: MediaStatus; // attachment pipeline state (ADR-0016); absent without media
  media_text?: string; // text derived from the attachment (audio transcript); untrusted, plain text only
  media_text_status?: 'pending' | 'done' | 'empty' | 'failed' | 'skipped';
  media_text_suspicious?: boolean; // the text looks addressed to an AI model
  // Why the message failed or is uncertain: a short class, or the provider's own code and title for a late failure.
  failure_reason?: string;
  // Who sent an outbound message (absent for inbound): a person, an external app, automation, or the phone itself.
  sender_kind?: 'agent' | 'external_app' | 'automation' | 'device';
  // E1.3: the attendance name a person's message left with (absent when it left without a header). `body` is always the typed text.
  sent_as_name?: string;
  // ADR-0062 G2: in a group conversation, who wrote each inbound message (never set for a 1:1 conversation).
  author_participant_id?: string;
  author_name?: string;
  author_phone?: string;
  // The message this one answers (quotes), when it is in the same conversation.
  reply_to_message_id?: string;
  media_urls?: string[]; // DEPRECATED: use /api/v1/tenants/{id}/messages/{id}/media instead
}

export interface PageResult<T> {
  items: T[];
  has_more: boolean;
  next_cursor?: string;
}

export type ConversationPageResult = PageResult<ConversationItem>;
export type MessagePageResult = PageResult<MessageItem>;

// M05.2 - SSE realtime events
export interface RealtimeEvent {
  type: string; // "conversation_created", "message_received", "status_changed"
  id: string; // conversation_id ou message_id
  timestamp: string;
  data: ConversationItem | MessageItem | any;
}
