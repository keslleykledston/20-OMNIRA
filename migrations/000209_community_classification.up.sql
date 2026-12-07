-- ADR-0061: classificação determinística (regra) e sugestão estruturada por IA de Comunidade, distintas de
-- wa_group_message_suggestions (ADR-0056, triagem por mensagem). Regra/sugestão nunca aplicam por si só: uma
-- regra só é consultada pela aplicação ao classificar (Fase 2); aprovar uma sugestão grava em
-- community_item_links com origin='ai_suggested_approved' (Fase 2) — esta migration só guarda o dado.
CREATE TABLE community_classification_rules (
  id                               UUID PRIMARY KEY DEFAULT uuid_generate_v4(),
  tenant_id                        UUID NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
  name                             TEXT NOT NULL CHECK (char_length(btrim(name)) BETWEEN 1 AND 200),
  priority                         INTEGER NOT NULL DEFAULT 100,
  is_active                        BOOLEAN NOT NULL DEFAULT true,
  match_channel_connection_id      UUID,
  match_provider_group_id_pattern  TEXT CHECK (match_provider_group_id_pattern IS NULL OR char_length(match_provider_group_id_pattern) <= 200),
  match_name_pattern               TEXT CHECK (match_name_pattern IS NULL OR char_length(match_name_pattern) <= 200),
  match_account_id                 UUID,
  target_community_id              UUID NOT NULL,
  target_classification            TEXT NOT NULL DEFAULT 'primary' CHECK (target_classification IN ('primary','secondary')),
  created_by                       UUID REFERENCES users(id) ON DELETE SET NULL,
  updated_by                       UUID REFERENCES users(id) ON DELETE SET NULL,
  created_at                       TIMESTAMPTZ NOT NULL DEFAULT now(),
  updated_at                       TIMESTAMPTZ NOT NULL DEFAULT now(),
  UNIQUE (tenant_id, id),
  -- uma regra sem nenhum critério casaria com todo grupo/conversa; pelo menos um critério é obrigatório
  CHECK (match_channel_connection_id IS NOT NULL OR match_provider_group_id_pattern IS NOT NULL
         OR match_name_pattern IS NOT NULL OR match_account_id IS NOT NULL),
  FOREIGN KEY (tenant_id, match_channel_connection_id) REFERENCES channel_connections (tenant_id, id) ON DELETE CASCADE,
  FOREIGN KEY (tenant_id, match_account_id) REFERENCES customer_accounts (tenant_id, id) ON DELETE CASCADE,
  FOREIGN KEY (tenant_id, target_community_id) REFERENCES operational_communities (tenant_id, id) ON DELETE CASCADE
);
CREATE INDEX community_classification_rules_tenant_active_idx ON community_classification_rules (tenant_id, is_active, priority);

CREATE TABLE community_classification_suggestions (
  id                          UUID PRIMARY KEY DEFAULT uuid_generate_v4(),
  tenant_id                   UUID NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
  group_id                    UUID,
  conversation_id             UUID,
  suggested_community_id      UUID,
  suggested_account_id        UUID,
  suggested_operational_type  TEXT CHECK (suggested_operational_type IS NULL OR suggested_operational_type IN
                                ('direct','outsourced_isp','client_group','monitoring','internal','unclassified')),
  confidence                  NUMERIC(3,2) CHECK (confidence IS NULL OR (confidence >= 0 AND confidence <= 1)),
  evidence                    TEXT NOT NULL DEFAULT '' CHECK (char_length(evidence) <= 2000),
  reason                      TEXT NOT NULL DEFAULT '' CHECK (char_length(reason) <= 500),
  needs_review                BOOLEAN NOT NULL DEFAULT true,
  status                      TEXT NOT NULL DEFAULT 'pending' CHECK (status IN ('pending','approved','rejected')),
  decided_by                  UUID REFERENCES users(id) ON DELETE SET NULL,
  decided_at                  TIMESTAMPTZ,
  created_at                  TIMESTAMPTZ NOT NULL DEFAULT now(),
  UNIQUE (tenant_id, id),
  CHECK ((group_id IS NOT NULL) <> (conversation_id IS NOT NULL)),
  CHECK ((status = 'pending') = (decided_at IS NULL)),
  FOREIGN KEY (tenant_id, group_id) REFERENCES wa_groups (tenant_id, id) ON DELETE CASCADE,
  FOREIGN KEY (tenant_id, conversation_id) REFERENCES conversations (tenant_id, id) ON DELETE CASCADE,
  FOREIGN KEY (tenant_id, suggested_community_id) REFERENCES operational_communities (tenant_id, id) ON DELETE CASCADE,
  FOREIGN KEY (tenant_id, suggested_account_id) REFERENCES customer_accounts (tenant_id, id) ON DELETE CASCADE
);
-- no máximo uma sugestão pendente por item: uma nova rodada de classificação encontra a mesma linha
CREATE UNIQUE INDEX community_classification_suggestions_live_group_uq ON community_classification_suggestions (tenant_id, group_id)
  WHERE status = 'pending' AND group_id IS NOT NULL;
CREATE UNIQUE INDEX community_classification_suggestions_live_conversation_uq ON community_classification_suggestions (tenant_id, conversation_id)
  WHERE status = 'pending' AND conversation_id IS NOT NULL;
CREATE INDEX community_classification_suggestions_pending_idx ON community_classification_suggestions (tenant_id, status, created_at DESC)
  WHERE status = 'pending';

DO $$
DECLARE t TEXT;
BEGIN
  FOREACH t IN ARRAY ARRAY['community_classification_rules','community_classification_suggestions'] LOOP
    EXECUTE format('ALTER TABLE %I ENABLE ROW LEVEL SECURITY', t);
    EXECUTE format('ALTER TABLE %I FORCE ROW LEVEL SECURITY', t);
    EXECUTE format('CREATE POLICY %I ON %I FOR SELECT USING (has_active_membership(tenant_id, current_user_id()) OR is_system_admin())', t || '_read_tenant', t);
    EXECUTE format('CREATE POLICY %I ON %I FOR INSERT WITH CHECK (has_active_membership(tenant_id, current_user_id()) OR is_system_admin())', t || '_insert_tenant', t);
    EXECUTE format('CREATE POLICY %I ON %I FOR UPDATE USING (has_active_membership(tenant_id, current_user_id()) OR is_system_admin()) WITH CHECK (has_active_membership(tenant_id, current_user_id()) OR is_system_admin())', t || '_update_tenant', t);
    EXECUTE format('GRANT SELECT, INSERT, UPDATE ON %I TO omnira_app', t);
  END LOOP;
END $$;
-- regra de classificação é configuração pura: admin pode excluir de verdade. omnira_app já tem o DELETE
-- concedido por padrão (migration 000006), mas FORCE ROW LEVEL SECURITY exige uma policy própria também
-- para DELETE — sem ela, o comando roda mas afeta 0 linhas (não é um erro, só nunca encontra nada a apagar).
CREATE POLICY community_classification_rules_delete_tenant ON community_classification_rules
  FOR DELETE USING (has_active_membership(tenant_id, current_user_id()) OR is_system_admin());
-- sugestão da IA é histórico de decisão (aprovada/rejeitada) — mesma regra de wa_group_proposals: "a
-- decision is a record". Revoga o DELETE que o default privilege concede por padrão.
REVOKE DELETE ON community_classification_suggestions FROM omnira_app;
