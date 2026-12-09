-- OMNIRA: tamanho das tabelas que 000208-000225 travam. SOMENTE LEITURA. Rodar pelo dono, em horário calmo.
-- psql -X -f prod-size-readonly.sql   (qualquer papel que leia o catálogo; as contagens usam estimativas do catálogo, sem varrer tabela)
BEGIN READ ONLY;
SET LOCAL statement_timeout = '15s';
SET LOCAL lock_timeout = '1s';
SELECT version();
SELECT c.relname,
       pg_size_pretty(pg_total_relation_size(c.oid)) AS total,
       pg_size_pretty(pg_relation_size(c.oid))       AS heap,
       pg_size_pretty(pg_indexes_size(c.oid))        AS indexes,
       c.reltuples::bigint                           AS linhas_estimadas,
       s.n_live_tup, s.n_dead_tup, s.last_autovacuum, s.last_autoanalyze
  FROM pg_class c LEFT JOIN pg_stat_user_tables s ON s.relid = c.oid
 WHERE c.relkind = 'r' AND c.relnamespace = 'public'::regnamespace
   AND c.relname IN ('messages', 'conversations', 'wa_group_messages', 'wa_groups', 'channel_participants', 'intelligence_jobs',
                     'routing_decisions', 'ambiguity_cases', 'wa_group_message_suggestions', 'group_message_topic_links',
                     'outbox_events', 'contacts', 'service_sessions')
 ORDER BY pg_total_relation_size(c.oid) DESC;
-- ritmo de escrita (para dimensionar o que acumula durante a janela): mensagens por hora no pico dos últimos 7 dias
SELECT date_trunc('hour', created_at) AS hora, count(*) AS mensagens
  FROM messages WHERE created_at > now() - interval '7 days'
 GROUP BY 1 ORDER BY 2 DESC LIMIT 5;
SELECT pg_size_pretty(pg_database_size(current_database())) AS banco;
SELECT max(version) AS ultima_migration FROM schema_migrations;
ROLLBACK;
