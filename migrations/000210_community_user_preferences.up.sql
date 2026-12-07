-- ADR-0061: preferência de UI por usuário (favorito, expandido/recolhido, ordenação customizada) por
-- comunidade. Fica no servidor (não só localStorage) para seguir o usuário entre dispositivos (seção 6 do
-- pacote: "preferência persistente de expansão por usuário").
CREATE TABLE community_user_preferences (
  id                UUID PRIMARY KEY DEFAULT uuid_generate_v4(),
  tenant_id         UUID NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
  user_id           UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  community_id      UUID NOT NULL,
  is_favorite       BOOLEAN NOT NULL DEFAULT false,
  is_expanded       BOOLEAN NOT NULL DEFAULT true,
  custom_sort_order INTEGER,
  updated_at        TIMESTAMPTZ NOT NULL DEFAULT now(),
  UNIQUE (tenant_id, id),
  UNIQUE (tenant_id, user_id, community_id),
  FOREIGN KEY (tenant_id, community_id) REFERENCES operational_communities (tenant_id, id) ON DELETE CASCADE
);

ALTER TABLE community_user_preferences ENABLE ROW LEVEL SECURITY;
ALTER TABLE community_user_preferences FORCE ROW LEVEL SECURITY;
-- além do isolamento por tenant, cada linha só é visível/editável pelo PRÓPRIO usuário — preferência de
-- outro membro do mesmo tenant não é um dado compartilhado.
CREATE POLICY community_user_preferences_read_own ON community_user_preferences
  FOR SELECT USING ((has_active_membership(tenant_id, current_user_id()) AND user_id = current_user_id()) OR is_system_admin());
CREATE POLICY community_user_preferences_insert_own ON community_user_preferences
  FOR INSERT WITH CHECK ((has_active_membership(tenant_id, current_user_id()) AND user_id = current_user_id()) OR is_system_admin());
CREATE POLICY community_user_preferences_update_own ON community_user_preferences
  FOR UPDATE USING ((has_active_membership(tenant_id, current_user_id()) AND user_id = current_user_id()) OR is_system_admin())
  WITH CHECK ((has_active_membership(tenant_id, current_user_id()) AND user_id = current_user_id()) OR is_system_admin());
CREATE POLICY community_user_preferences_delete_own ON community_user_preferences
  FOR DELETE USING ((has_active_membership(tenant_id, current_user_id()) AND user_id = current_user_id()) OR is_system_admin());

GRANT SELECT, INSERT, UPDATE, DELETE ON community_user_preferences TO omnira_app;
