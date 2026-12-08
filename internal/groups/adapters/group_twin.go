package adapters

// ADR-0061 G3: one copy of a group message's media and of its analysis.
//
// Since G2 (OMNIRA_GROUP_CONVERSATIONS_ENABLED on) a message of an ENABLED group that is in attendance has two rows: its group record in
// wa_group_messages and its operational copy in `messages` (same transaction, same provider id). The file is downloaded ONCE, by the inbox
// pipeline (message_media), and the vision step runs ONCE, on that copy (message_media_analysis, internal/media/adapters.EnqueueVision, under
// the same group consent the group pipeline uses). The group pipeline's own rows (wa_group_message_media/_analysis) exist only for messages
// that never got a conversation copy with a file: pending capture, history before the attendance (the backfill copies text, not files),
// the flag off, and phone ("device") messages, whose media the inbox pipeline does not download.
//
// Every group reader therefore resolves a message's media and caption as: the group pipeline's row when it exists, else the conversation
// copy's ("twin"). Exactly one of the two exists for any message, so nothing is counted twice and nothing is lost. The twin is found by the
// same key the dedup uses: tenant + the group's connection + provider message id, restricted to messages of a conversation of THE SAME group
// (a provider id is not proven unique across groups of one line; Codex MEDIUM). The lookups run
// in the caller's session: a person needs group.read to see the copy (RLS of migration 000210), the same permission the archive already
// requires; the observer and the vision step run as system.
//
// What wa_group_messages remains for: the group's complete record (every message the provider delivered for a captured group: pending
// capture, history before any attendance, our own sends' echoes, phone messages), the key the group AI hangs off (intelligence jobs, topic
// links, observer suggestions, archive batches) and the "delete history" target. It is never a second operational copy of media or analysis.

// groupTwinCaptionJoin is a LEFT JOIN LATERAL exposing <out>.body: the finished description/PDF text of the conversation copy of the
// wa_group_messages row aliased gm, when that row has media. Callers COALESCE it after the group pipeline's own analysis.
func groupTwinCaptionJoin(gm, out string) string {
	return `LEFT JOIN LATERAL (
	    SELECT ma.body FROM wa_groups twg
	    JOIN messages tm ON tm.tenant_id = twg.tenant_id AND tm.channel_connection_id = twg.channel_connection_id
	                    AND tm.provider_message_id = ` + gm + `.provider_message_id AND tm.in_group_conversation
	    JOIN conversations tc ON tc.tenant_id = tm.tenant_id AND tc.id = tm.conversation_id AND tc.wa_group_id = twg.id
	    JOIN message_media_analysis ma ON ma.tenant_id = tm.tenant_id AND ma.message_id = tm.id AND ma.status = 'done'
	                                  AND ma.kind IN ('description', 'document_text')
	    WHERE ` + gm + `.media_ref <> '' AND twg.tenant_id = ` + gm + `.tenant_id AND twg.id = ` + gm + `.group_id
	    LIMIT 1) ` + out + ` ON true`
}
