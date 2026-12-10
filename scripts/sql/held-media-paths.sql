-- Files of the media backup's source (the store's clean/ area, /opt/omnira-media/clean) that are under an ACTIVE legal hold, as paths relative to it: <tenant_id>/<media id>
-- (internal/media/adapters/filestore.go). Used by scripts/backup-omnira-media.sh so the backup copies are never pruned for evidence the application keeps; the same
-- protection the retention sweeps apply (retention_media_held / retention_group_media_held). Inbound files and group-capture files live in that area; quarantine/ and
-- outbound/ are not part of that backup (see docs/ops/MEDIA.md), so they are not listed.
SELECT mm.tenant_id || '/' || mm.id
  FROM message_media mm
  LEFT JOIN messages m ON m.tenant_id = mm.tenant_id AND m.id = mm.message_id
 WHERE mm.file_purged_at IS NULL AND retention_media_held(mm.tenant_id, m.conversation_id)
UNION ALL
SELECT wm.tenant_id || '/' || wm.id
  FROM wa_group_message_media wm
  LEFT JOIN wa_group_messages gm ON gm.tenant_id = wm.tenant_id AND gm.id = wm.group_message_id
 WHERE wm.file_purged_at IS NULL AND retention_group_media_held(wm.tenant_id, gm.group_id);
