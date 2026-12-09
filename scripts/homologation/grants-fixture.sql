-- legacy_all contracts only exist from before migration 000219 (a trigger forbids creating new ones): this THROWAWAY fixture (never the homologation or
-- production database) switches triggers off for its own session to reproduce them.
SET session_replication_role = replica;
-- SYNTHETIC fixture for scripts/homologation/grants-inventory.sh (homologation/throwaway database ONLY; never production).
-- Same shapes as the sample data of scripts/test-migration-sequence.sh (000219/000229): contracts in every encoding of the queue scope and
-- grants with and without conversation.read. Fixed ids (f...): `-v teardown=1` removes exactly these rows (cascades from tenants/hub/users).
--   psql -v ON_ERROR_STOP=1 [-v teardown=1] -f scripts/homologation/grants-fixture.sql
\if :{?teardown}
DELETE FROM service_hubs WHERE id = 'f3000000-0000-0000-0000-000000000001';
DELETE FROM tenants WHERE id::text LIKE 'f1000000-0000-0000-0000-00000000000%';
DELETE FROM users WHERE id::text LIKE 'f2000000-0000-0000-0000-00000000000%';
\else
INSERT INTO tenants(id, legal_name, status) VALUES
  ('f1000000-0000-0000-0000-000000000001', 'Fixture T1 legacy_all (sem marca)', 'active'),
  ('f1000000-0000-0000-0000-000000000002', 'Fixture T2 listed', 'active'),
  ('f1000000-0000-0000-0000-000000000003', 'Fixture T3 listed vazio', 'active'),
  ('f1000000-0000-0000-0000-000000000004', 'Fixture T4 none', 'active'),
  ('f1000000-0000-0000-0000-000000000005', 'Fixture T5 legacy_all (marcado)', 'active');
INSERT INTO users(id, external_subject, email, status) VALUES
  ('f2000000-0000-0000-0000-000000000001', 'fixture-u1', 'fixture-u1@example.invalid', 'active'),
  ('f2000000-0000-0000-0000-000000000002', 'fixture-u2', 'fixture-u2@example.invalid', 'active');
INSERT INTO queues(id, tenant_id, name) VALUES ('f4000000-0000-0000-0000-000000000001', 'f1000000-0000-0000-0000-000000000002', 'Fixture q1');
INSERT INTO service_hubs(id, name) VALUES ('f3000000-0000-0000-0000-000000000001', 'Fixture hub');
INSERT INTO hub_tenant_service_contracts(id, hub_id, tenant_id, service_scope, delegable_permissions) VALUES
  ('f5000000-0000-0000-0000-000000000001', 'f3000000-0000-0000-0000-000000000001', 'f1000000-0000-0000-0000-000000000001', '{}',
     '{conversation.read,conversation.claim,conversation.reply,conversation.transfer,media.read,contact.read}'),
  ('f5000000-0000-0000-0000-000000000002', 'f3000000-0000-0000-0000-000000000001', 'f1000000-0000-0000-0000-000000000002',
     '{"queues":"listed","queue_ids":["f4000000-0000-0000-0000-000000000001"]}', '{conversation.read,conversation.claim,contact.read}'),
  ('f5000000-0000-0000-0000-000000000003', 'f3000000-0000-0000-0000-000000000001', 'f1000000-0000-0000-0000-000000000003',
     '{"queues":"none","queue_ids":[]}', '{}'),
  ('f5000000-0000-0000-0000-000000000004', 'f3000000-0000-0000-0000-000000000001', 'f1000000-0000-0000-0000-000000000004',
     '{"queues":"none"}', '{}'),
  ('f5000000-0000-0000-0000-000000000005', 'f3000000-0000-0000-0000-000000000001', 'f1000000-0000-0000-0000-000000000005',
     '{"queues":"legacy_all"}', '{conversation.read}');
INSERT INTO hub_memberships(hub_id, user_id, role_id)
  SELECT 'f3000000-0000-0000-0000-000000000001', u, r.id FROM roles r, (VALUES ('f2000000-0000-0000-0000-000000000001'::uuid), ('f2000000-0000-0000-0000-000000000002'::uuid)) v(u)
   WHERE r.key = 'hub_agent' AND r.tenant_id IS NULL;
-- grants: three live ones WITHOUT conversation.read (U1@T1, U1@T3, U2@T4), live ones WITH it (U1@T2, U2@T5), a revoked one and an expired one
INSERT INTO effective_access_grants(id, hub_id, user_id, tenant_id, service_contract_id, can_reply, status, valid_until) VALUES
  ('f6000000-0000-0000-0000-000000000001', 'f3000000-0000-0000-0000-000000000001', 'f2000000-0000-0000-0000-000000000001', 'f1000000-0000-0000-0000-000000000001', 'f5000000-0000-0000-0000-000000000001', true,  'active',  NULL),
  ('f6000000-0000-0000-0000-000000000002', 'f3000000-0000-0000-0000-000000000001', 'f2000000-0000-0000-0000-000000000001', 'f1000000-0000-0000-0000-000000000002', 'f5000000-0000-0000-0000-000000000002', false, 'active',  NULL),
  ('f6000000-0000-0000-0000-000000000003', 'f3000000-0000-0000-0000-000000000001', 'f2000000-0000-0000-0000-000000000001', 'f1000000-0000-0000-0000-000000000003', 'f5000000-0000-0000-0000-000000000003', false, 'active',  NULL),
  ('f6000000-0000-0000-0000-000000000004', 'f3000000-0000-0000-0000-000000000001', 'f2000000-0000-0000-0000-000000000002', 'f1000000-0000-0000-0000-000000000004', 'f5000000-0000-0000-0000-000000000004', true,  'active',  NULL),
  ('f6000000-0000-0000-0000-000000000005', 'f3000000-0000-0000-0000-000000000001', 'f2000000-0000-0000-0000-000000000002', 'f1000000-0000-0000-0000-000000000005', 'f5000000-0000-0000-0000-000000000005', false, 'active',  NULL),
  ('f6000000-0000-0000-0000-000000000006', 'f3000000-0000-0000-0000-000000000001', 'f2000000-0000-0000-0000-000000000002', 'f1000000-0000-0000-0000-000000000001', 'f5000000-0000-0000-0000-000000000001', false, 'revoked', NULL),
  ('f6000000-0000-0000-0000-000000000007', 'f3000000-0000-0000-0000-000000000001', 'f2000000-0000-0000-0000-000000000002', 'f1000000-0000-0000-0000-000000000002', 'f5000000-0000-0000-0000-000000000002', false, 'active',  NULL);
UPDATE effective_access_grants SET permissions = '{conversation.read}' WHERE id IN ('f6000000-0000-0000-0000-000000000002', 'f6000000-0000-0000-0000-000000000005');
UPDATE effective_access_grants SET valid_from = now() - interval '2 days', valid_until = now() - interval '1 day' WHERE id = 'f6000000-0000-0000-0000-000000000007';
UPDATE effective_access_grants SET permissions = '{media.read}' WHERE id = 'f6000000-0000-0000-0000-000000000004';
\endif
RESET session_replication_role;
