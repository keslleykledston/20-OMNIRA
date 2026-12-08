package adapters

// ADR-0061 G3/G3b: one row per group message, one copy of its media and of its analysis.
//
// A group message is stored once (G3b, migration 000219): in `messages` when it went into a group conversation, else in wa_group_messages (the
// capture: pending group, flag off, history from before the attendance, a phone message while no attendance is open). When a conversation is
// opened the recent capture is copied into it and the copied capture rows are PROMOTED (wa_group_messages.message_id): the copy is the message
// from then on. Every group reader goes through the view group_message_log: the capture rows that were not promoted, plus the group
// conversation messages a group would have seen (no private notes, no unsent sends). Its id is the message's identity for the group AI
// (suggestions, topic links, routing decisions, ambiguity cases, intelligence jobs), and `source` says which table holds it.
//
// Media: the file of a message written into `messages` is downloaded ONCE, by the inbox pipeline (message_media), and analysed ONCE, on that row
// (message_media_analysis, under the group consent). The group pipeline (wa_group_message_media/_analysis) only ever holds capture rows, a
// promoted one included: that is where the file of history copied into a conversation stays (the backfill never downloads again).
//
// The view is security_invoker: a person needs group.read to see the conversation rows (RLS of migration 000210), the same permission the
// archive already requires; the observer, the vision step, the external API and the intelligence worker run as system.

// groupCaptionJoin is a LEFT JOIN LATERAL exposing <out>.body: the finished image description / PDF text of the group_message_log row aliased
// v. A capture row: its group pipeline analysis. A conversation message: the inbox pipeline analysis of the message, else (history copied into
// the conversation, whose file stayed with the group pipeline) the analysis of its promoted capture row.
func groupCaptionJoin(v, out string) string {
	return `LEFT JOIN LATERAL (
	    SELECT x.body FROM (
	      SELECT a.body, 1 AS pref FROM wa_group_message_analysis a
	       WHERE ` + v + `.source = 'capture' AND a.tenant_id = ` + v + `.tenant_id AND a.group_message_id = ` + v + `.id AND a.status = 'done'
	      UNION ALL
	      SELECT ma.body, 2 FROM message_media_analysis ma
	       WHERE ` + v + `.source = 'conversation' AND ma.tenant_id = ` + v + `.tenant_id AND ma.message_id = ` + v + `.id AND ma.status = 'done'
	         AND ma.kind IN ('description', 'document_text')
	      UNION ALL
	      SELECT a.body, 3 FROM wa_group_messages p
	        JOIN wa_group_message_analysis a ON a.tenant_id = p.tenant_id AND a.group_message_id = p.id AND a.status = 'done'
	       WHERE ` + v + `.source = 'conversation' AND p.tenant_id = ` + v + `.tenant_id AND p.message_id = ` + v + `.id
	    ) x ORDER BY x.pref LIMIT 1) ` + out + ` ON true`
}
