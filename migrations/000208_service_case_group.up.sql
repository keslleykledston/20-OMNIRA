-- Group origin is optional; existing cases remain unchanged. Tenant-composite FK prevents cross-company links.
ALTER TABLE service_cases ADD COLUMN origin_group_id UUID;
ALTER TABLE service_cases ADD CONSTRAINT service_cases_origin_group_fk FOREIGN KEY (tenant_id, origin_group_id) REFERENCES wa_groups (tenant_id, id) ON DELETE RESTRICT;
CREATE INDEX service_cases_origin_group_idx ON service_cases (tenant_id, origin_group_id, opened_at DESC, id DESC) WHERE origin_group_id IS NOT NULL;
-- Only direct actors with group access may attach a group.
CREATE POLICY service_cases_group_direct_only ON service_cases AS RESTRICTIVE FOR INSERT
  WITH CHECK (origin_group_id IS NULL OR (
    acting_hub() IS NULL AND actor_has_permission(tenant_id, current_user_id(), 'group.read')
  ));
CREATE FUNCTION service_case_group_immutable() RETURNS trigger LANGUAGE plpgsql SET search_path = pg_catalog, public, pg_temp AS $$
BEGIN
  IF NEW.origin_group_id IS DISTINCT FROM OLD.origin_group_id THEN
    RAISE EXCEPTION 'case group origin is immutable' USING ERRCODE = '23514';
  END IF;
  RETURN NEW;
END $$;
CREATE TRIGGER service_case_group_immutable BEFORE UPDATE ON service_cases FOR EACH ROW EXECUTE FUNCTION service_case_group_immutable();
ALTER TABLE service_cases ADD CONSTRAINT service_cases_one_origin_kind CHECK (origin_group_id IS NULL OR origin_session_id IS NULL);
-- A case discloses its group origin; require the existing group-read permission to read it.
CREATE POLICY service_cases_group_read_permission ON service_cases AS RESTRICTIVE FOR SELECT
  USING (origin_group_id IS NULL OR actor_has_permission(tenant_id, current_user_id(), 'group.read'));
-- Until group access is supported in Hub, it cannot read a group-origin case.
CREATE POLICY service_cases_group_direct_read ON service_cases AS RESTRICTIVE FOR SELECT
  USING (origin_group_id IS NULL OR acting_hub() IS NULL);
CREATE FUNCTION service_case_session_check_group() RETURNS trigger LANGUAGE plpgsql SET search_path = pg_catalog, public, pg_temp AS $$
BEGIN
  IF NOT EXISTS (SELECT 1 FROM public.service_cases WHERE tenant_id = NEW.tenant_id AND id = NEW.case_id AND origin_group_id IS NULL) THEN
    RAISE EXCEPTION 'session cannot be linked to this case' USING ERRCODE = '23514';
  END IF;
  RETURN NEW;
END $$;
CREATE TRIGGER service_case_session_check_group BEFORE INSERT ON service_case_sessions FOR EACH ROW EXECUTE FUNCTION service_case_session_check_group();
