-- OMNIRA Copilot (docs/product/COPILOT-WORKSPACE-API-CONTRACT.md §3): the agent's PRIVATE assistant chat per conversation, and the actions it proposes.
-- Private by design: every row carries its author's user_id and RLS shows a row ONLY to that user (not to other agents, not to a system admin): the
-- assistant's history is not the customer's and is not a shared summary. The model has no authority: a proposal is a row in state 'proposed' that only a
-- person's explicit confirmation (payload_hash bound) can move to 'confirmed'/'executing'.
CREATE TABLE copilot_sessions (
  id              UUID PRIMARY KEY DEFAULT uuid_generate_v4(),
  tenant_id       UUID NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
  user_id         UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  conversation_id UUID NOT NULL,
  company_id      TEXT CHECK (company_id IS NULL OR char_length(company_id) <= 128),
  created_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
  updated_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
  UNIQUE (tenant_id, id),
  UNIQUE (tenant_id, id, user_id),
  UNIQUE (tenant_id, user_id, conversation_id),
  FOREIGN KEY (tenant_id, conversation_id) REFERENCES conversations(tenant_id, id) ON DELETE CASCADE
);

CREATE TABLE copilot_messages (
  id                UUID PRIMARY KEY DEFAULT uuid_generate_v4(),
  tenant_id         UUID NOT NULL,
  user_id           UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  session_id        UUID NOT NULL,
  role              TEXT NOT NULL CHECK (role IN ('user','assistant')),
  text              TEXT NOT NULL CHECK (char_length(text) <= 12000),
  sources           JSONB NOT NULL DEFAULT '[]'::jsonb CHECK (pg_column_size(sources) <= 16384),
  uncertainty       TEXT NOT NULL DEFAULT 'none' CHECK (uncertainty IN ('none','partial','insufficient')),
  client_request_id TEXT CHECK (client_request_id IS NULL OR char_length(client_request_id) BETWEEN 8 AND 64),
  company_id        TEXT CHECK (company_id IS NULL OR char_length(company_id) <= 128),
  created_at        TIMESTAMPTZ NOT NULL DEFAULT now(),
  FOREIGN KEY (tenant_id, session_id, user_id) REFERENCES copilot_sessions(tenant_id, id, user_id) ON DELETE CASCADE
);
-- a retry of the same request returns the first answer instead of asking the model (and paying) again
CREATE UNIQUE INDEX copilot_messages_request_idx ON copilot_messages (tenant_id, session_id, client_request_id, role) WHERE client_request_id IS NOT NULL;
CREATE INDEX copilot_messages_session_idx ON copilot_messages (tenant_id, session_id, created_at);

CREATE TABLE copilot_proposals (
  id           UUID PRIMARY KEY DEFAULT uuid_generate_v4(),
  tenant_id    UUID NOT NULL,
  user_id      UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  session_id   UUID NOT NULL,
  message_id   UUID REFERENCES copilot_messages(id) ON DELETE SET NULL,
  kind         TEXT NOT NULL CHECK (kind IN ('reply_draft','internal_note','new_demand','new_ticket','ticket_followup','ticket_status','link_ticket')),
  state        TEXT NOT NULL DEFAULT 'proposed' CHECK (state IN ('proposed','confirmed','executing','done','cancelled','expired','uncertain','failed')),
  company_id   TEXT CHECK (company_id IS NULL OR char_length(company_id) <= 128),
  summary      TEXT NOT NULL DEFAULT '' CHECK (char_length(summary) <= 300),
  payload      JSONB NOT NULL DEFAULT '{}'::jsonb CHECK (pg_column_size(payload) <= 16384),
  payload_hash TEXT NOT NULL CHECK (char_length(payload_hash) = 64),
  visibility   TEXT CHECK (visibility IS NULL OR visibility IN ('private','public')),
  result       JSONB CHECK (result IS NULL OR pg_column_size(result) <= 8192),
  error        TEXT NOT NULL DEFAULT '' CHECK (char_length(error) <= 300),
  expires_at   TIMESTAMPTZ NOT NULL,
  created_at   TIMESTAMPTZ NOT NULL DEFAULT now(),
  decided_at   TIMESTAMPTZ,
  executed_at  TIMESTAMPTZ,
  FOREIGN KEY (tenant_id, session_id, user_id) REFERENCES copilot_sessions(tenant_id, id, user_id) ON DELETE CASCADE
);
CREATE INDEX copilot_proposals_session_idx ON copilot_proposals (tenant_id, session_id, created_at DESC);

DO $$
DECLARE t TEXT;
BEGIN
  FOREACH t IN ARRAY ARRAY['copilot_sessions','copilot_messages','copilot_proposals'] LOOP
    EXECUTE format('ALTER TABLE %I ENABLE ROW LEVEL SECURITY', t);
    EXECUTE format('ALTER TABLE %I FORCE ROW LEVEL SECURITY', t);
    -- private to the author, and only while the author is an ACTIVE member of the tenant (a revoked membership loses the history at once)
    EXECUTE format('CREATE POLICY %I ON %I FOR ALL USING (user_id = current_user_id() AND has_active_membership(tenant_id, current_user_id())) WITH CHECK (user_id = current_user_id() AND has_active_membership(tenant_id, current_user_id()))', t || '_own', t);
    EXECUTE format('GRANT SELECT, INSERT, UPDATE, DELETE ON %I TO omnira_app', t);
  END LOOP;
END $$;
