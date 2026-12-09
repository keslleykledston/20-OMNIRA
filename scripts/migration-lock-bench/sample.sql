SELECT to_char(clock_timestamp(), 'HH24:MI:SS.MS'), a.application_name, a.pid, coalesce(l.relation::regclass::text, l.locktype), l.mode, l.granted,
       round(extract(epoch FROM clock_timestamp() - a.query_start)::numeric, 3)
  FROM pg_locks l JOIN pg_stat_activity a ON a.pid = l.pid
 WHERE a.datname = current_database() AND a.pid <> pg_backend_pid()
   AND (NOT l.granted OR (a.application_name = 'migrate' AND l.relation IN ('messages'::regclass, 'wa_group_messages'::regclass, 'channel_participants'::regclass, 'conversations'::regclass)));
