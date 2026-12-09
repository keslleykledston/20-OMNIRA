SET LOCAL lock_timeout = '5s';
DROP TABLE IF EXISTS flow_http_calls;
DROP FUNCTION IF EXISTS flow_http_destination_for_call(UUID, UUID);
DROP FUNCTION IF EXISTS flow_http_destination_has_secret(UUID, UUID);
DROP TABLE IF EXISTS flow_http_destinations;
