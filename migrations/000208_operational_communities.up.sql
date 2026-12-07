-- ADR-0061: Comunidades Operacionais — agrupador organizacional tenant-scoped sobre wa_groups/conversations.
-- Camada puramente organizacional: nunca concede acesso a dados (quem pode ler um grupo/conversa continua
-- decidido só pela RLS de wa_groups/conversations), nunca move/duplica mensagens, nunca cria atendimento.
CREATE TABLE operational_communities (
  id                  UUID PRIMARY KEY DEFAULT uuid_generate_v4(),
  tenant_id           UUID NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
  name                TEXT NOT NULL CHECK (char_length(btrim(name)) BETWEEN 1 AND 200),
  description         TEXT NOT NULL DEFAULT '' CHECK (char_length(description) <= 2000),
  icon                TEXT CHECK (icon IS NULL OR char_length(icon) <= 60),
  color               TEXT CHECK (color IS NULL OR color ~ '^#[0-9a-fA-F]{6}$'),
  -- mapeia os Cenários A-F do pacote "Operational Communities & Group Management"
  operational_type    TEXT NOT NULL DEFAULT 'unclassified' CHECK (operational_type IN
                        ('direct','outsourced_isp','client_group','monitoring','internal','unclassified')),
  primary_account_id  UUID,
  -- texto opaco, nunca dado sensível de contrato — mesmo padrão de hub_tenant_relationships.service_reference (ADR-0059)
  contract_reference  TEXT CHECK (contract_reference IS NULL OR char_length(contract_reference) <= 200),
  sort_order          INTEGER NOT NULL DEFAULT 0,
  status              TEXT NOT NULL DEFAULT 'active' CHECK (status IN ('active','archived')),
  created_by          UUID REFERENCES users(id) ON DELETE SET NULL,
  updated_by          UUID REFERENCES users(id) ON DELETE SET NULL,
  created_at          TIMESTAMPTZ NOT NULL DEFAULT now(),
  updated_at          TIMESTAMPTZ NOT NULL DEFAULT now(),
  archived_at         TIMESTAMPTZ,
  UNIQUE (tenant_id, id),
  CHECK ((status = 'archived') = (archived_at IS NOT NULL)),
  -- ON DELETE RESTRICT (não SET NULL): um FK composto com SET NULL zeraria tenant_id também, que é NOT NULL.
  -- Accounts nunca são apagadas de verdade (customer_accounts só arquiva), então nunca dispara na prática.
  FOREIGN KEY (tenant_id, primary_account_id) REFERENCES customer_accounts (tenant_id, id) ON DELETE RESTRICT
);
CREATE INDEX operational_communities_tenant_status_idx ON operational_communities (tenant_id, status, sort_order, lower(name));

-- Vínculo N:N comunidade <-> (grupo OU conversa). Exatamente uma comunidade principal por item (seção 4 do
-- pacote); secundárias são só organizacionais e nunca alteram o contexto de execução (nunca lidas por
-- roteamento/SLA/ERP). Remover um vínculo é soft (status='removed'): nunca apaga o grupo/conversa/mensagens.
CREATE TABLE community_item_links (
  id              UUID PRIMARY KEY DEFAULT uuid_generate_v4(),
  tenant_id       UUID NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
  community_id    UUID NOT NULL,
  group_id        UUID,
  conversation_id UUID,
  classification  TEXT NOT NULL DEFAULT 'secondary' CHECK (classification IN ('primary','secondary')),
  origin          TEXT NOT NULL CHECK (origin IN ('manual','rule','import','ai_suggested_approved')),
  status          TEXT NOT NULL DEFAULT 'active' CHECK (status IN ('active','removed')),
  created_by      UUID REFERENCES users(id) ON DELETE SET NULL,
  created_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
  removed_by      UUID REFERENCES users(id) ON DELETE SET NULL,
  removed_at      TIMESTAMPTZ,
  version         INTEGER NOT NULL DEFAULT 1 CHECK (version >= 1),
  UNIQUE (tenant_id, id),
  CHECK ((group_id IS NOT NULL) <> (conversation_id IS NOT NULL)), -- exatamente um alvo
  CHECK ((status = 'removed') = (removed_at IS NOT NULL)),
  FOREIGN KEY (tenant_id, community_id) REFERENCES operational_communities (tenant_id, id) ON DELETE CASCADE,
  -- FK composta com coluna NULL: MATCH SIMPLE (padrão do Postgres) não valida a constraint quando group_id/
  -- conversation_id é NULL, então o lado inativo fica livre — mesmo truque já usado em wa_group_proposals.
  FOREIGN KEY (tenant_id, group_id) REFERENCES wa_groups (tenant_id, id) ON DELETE CASCADE,
  FOREIGN KEY (tenant_id, conversation_id) REFERENCES conversations (tenant_id, id) ON DELETE CASCADE
);
-- uma comunidade principal por grupo/conversa, entre TODAS as comunidades (não só dentro de uma)
CREATE UNIQUE INDEX community_item_links_primary_group_uq ON community_item_links (tenant_id, group_id)
  WHERE classification = 'primary' AND status = 'active' AND group_id IS NOT NULL;
CREATE UNIQUE INDEX community_item_links_primary_conversation_uq ON community_item_links (tenant_id, conversation_id)
  WHERE classification = 'primary' AND status = 'active' AND conversation_id IS NOT NULL;
-- um grupo/conversa não se vincula duas vezes à MESMA comunidade (mas pode ter várias comunidades secundárias distintas)
CREATE UNIQUE INDEX community_item_links_group_community_uq ON community_item_links (tenant_id, community_id, group_id)
  WHERE status = 'active' AND group_id IS NOT NULL;
CREATE UNIQUE INDEX community_item_links_conversation_community_uq ON community_item_links (tenant_id, community_id, conversation_id)
  WHERE status = 'active' AND conversation_id IS NOT NULL;
CREATE INDEX community_item_links_group_idx ON community_item_links (tenant_id, group_id, status) WHERE group_id IS NOT NULL;
CREATE INDEX community_item_links_conversation_idx ON community_item_links (tenant_id, conversation_id, status) WHERE conversation_id IS NOT NULL;
CREATE INDEX community_item_links_community_idx ON community_item_links (tenant_id, community_id, status);

DO $$
DECLARE t TEXT;
BEGIN
  FOREACH t IN ARRAY ARRAY['operational_communities','community_item_links'] LOOP
    EXECUTE format('ALTER TABLE %I ENABLE ROW LEVEL SECURITY', t);
    EXECUTE format('ALTER TABLE %I FORCE ROW LEVEL SECURITY', t);
    EXECUTE format('CREATE POLICY %I ON %I FOR SELECT USING (has_active_membership(tenant_id, current_user_id()) OR is_system_admin())', t || '_read_tenant', t);
    EXECUTE format('CREATE POLICY %I ON %I FOR INSERT WITH CHECK (has_active_membership(tenant_id, current_user_id()) OR is_system_admin())', t || '_insert_tenant', t);
    EXECUTE format('CREATE POLICY %I ON %I FOR UPDATE USING (has_active_membership(tenant_id, current_user_id()) OR is_system_admin()) WITH CHECK (has_active_membership(tenant_id, current_user_id()) OR is_system_admin())', t || '_update_tenant', t);
    -- sem policy de DELETE: comunidade só arquiva (como customer_accounts); vínculo só marca removed (histórico).
    -- omnira_app ganha DELETE por padrão (ALTER DEFAULT PRIVILEGES, migration 000006) — precisa ser revogado
    -- explicitamente, mesmo padrão de wa_group_proposals: "a decision is a record".
    EXECUTE format('GRANT SELECT, INSERT, UPDATE ON %I TO omnira_app', t);
    EXECUTE format('REVOKE DELETE ON %I FROM omnira_app', t);
  END LOOP;
END $$;

-- Permissões (ADR-0061). community.read inclui tenant_agent de propósito — diferente de group.read (ADR-0015,
-- restrito a admin/supervisor): Comunidade é a navegação principal do agente de linha de frente (seção 1 do
-- pacote), não uma tela administrativa. community.manage (criar/editar/arquivar/classificar/regras) segue o
-- mesmo padrão de account.manage: só admin/supervisor.
INSERT INTO permissions(key, description) VALUES
  ('community.read',   'Read operational communities and their group/conversation classification'),
  ('community.manage', 'Create, edit, archive and classify operational communities')
ON CONFLICT (key) DO NOTHING;
INSERT INTO role_permissions(role_id, permission_key)
SELECT r.id, p.key FROM roles r CROSS JOIN permissions p
WHERE r.tenant_id IS NULL AND (
     (r.key IN ('tenant_admin','tenant_supervisor','tenant_agent') AND p.key = 'community.read')
  OR (r.key IN ('tenant_admin','tenant_supervisor') AND p.key = 'community.manage'))
ON CONFLICT DO NOTHING;
