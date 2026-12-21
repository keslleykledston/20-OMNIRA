package adapters

import (
	"context"
	"errors"
	"regexp"
	"strings"

	"github.com/google/uuid"

	platformdb "github.com/omnira/omnira/internal/platform/db"
)

// ParticipantRef identifies who wrote a message on a channel, in the provider's own terms (ADR-0017 Wave 2). It is NOT a
// conversation_participant (that is an OMNIRA agent). The id is provider- and connection-qualified, so the same id on
// another connection or tenant is another participant.
type ParticipantRef struct {
	TenantID     uuid.UUID
	ConnectionID uuid.UUID
	Provider     string
	ExternalID   string
	DisplayName  string
	ContactID    *uuid.UUID
}

// UpsertChannelParticipant is idempotent: a replayed webhook finds the same row. It never rebinds an existing Contact
// binding (the first one wins) and never blanks a known display name.
func UpsertChannelParticipant(ctx context.Context, q platformdb.Querier, ref ParticipantRef) (uuid.UUID, error) {
	if ref.TenantID == uuid.Nil || ref.ConnectionID == uuid.Nil {
		return uuid.Nil, errors.New("channel participant: tenant and connection are required")
	}
	ref.ExternalID = strings.TrimSpace(ref.ExternalID)
	if ref.ExternalID == "" || ref.Provider == "" {
		return uuid.Nil, errors.New("channel participant: provider and external id are required")
	}
	var id uuid.UUID
	err := q.QueryRow(ctx, `
		INSERT INTO channel_participants (tenant_id, channel_connection_id, provider, external_participant_id, display_name, contact_id)
		VALUES ($1,$2,$3,$4,$5,$6)
		ON CONFLICT (tenant_id, channel_connection_id, provider, external_participant_id) DO UPDATE SET
		  display_name = CASE WHEN EXCLUDED.display_name <> '' THEN EXCLUDED.display_name ELSE channel_participants.display_name END,
		  contact_id   = COALESCE(channel_participants.contact_id, EXCLUDED.contact_id),
		  last_seen_at = now(), updated_at = now()
		RETURNING id`,
		ref.TenantID, ref.ConnectionID, ref.Provider, ref.ExternalID, truncateRunes(ref.DisplayName, 200), ref.ContactID).Scan(&id)
	return id, err
}

// LinkConversationParticipant records that a participant took part in a conversation (idempotent).
func LinkConversationParticipant(ctx context.Context, q platformdb.Querier, tenantID, conversationID, participantID uuid.UUID, role string) error {
	var r *string
	if role != "" {
		r = &role
	}
	_, err := q.Exec(ctx, `
		INSERT INTO conversation_channel_participants (tenant_id, conversation_id, channel_participant_id, role)
		VALUES ($1,$2,$3,$4)
		ON CONFLICT (tenant_id, conversation_id, channel_participant_id) DO UPDATE SET last_seen_at = now()`,
		tenantID, conversationID, participantID, r)
	return err
}

func truncateRunes(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n])
	}
	return s
}

// Who wrote a message of a WhatsApp group (ADR-0062), as every message list computes it, so the inbox (members and Hub agents acting for the
// company) and the Hub's own tab show the same author under the same rule. Expects `messages m`; GroupAuthorJoins adds cp (the participant the
// message names) and pc (the contact bound to it). Both joins run under the caller's row-level rules: a participant is readable by whoever reads a
// group message it wrote (migration 000221); the contact only by who may read it (a Hub agent normally may not), so the name falls back to the
// participant's own. A message outside a group yields NULL / empty.
//
// Columns: author participant id, author name (contact's name -> participant's push name -> empty), author phone (contact's phone -> the number of a
// phone-shaped channel id -> empty; never an opaque @lid).
const GroupAuthorColumns = `CASE WHEN m.in_group_conversation THEN m.sender_channel_participant_id END,
		       CASE WHEN m.in_group_conversation THEN COALESCE(NULLIF(btrim(pc.display_name),''), NULLIF(btrim(cp.display_name),''), '') ELSE '' END,
		       CASE WHEN m.in_group_conversation THEN COALESCE(NULLIF(pc.phone_e164,''),
		            CASE WHEN cp.external_participant_id ~ '^[0-9]{8,15}@(c\.us|s\.whatsapp\.net)$' THEN '+' || split_part(cp.external_participant_id,'@',1) END, '')
		            ELSE '' END`

const GroupAuthorJoins = `LEFT JOIN channel_participants cp ON m.in_group_conversation AND cp.tenant_id=m.tenant_id AND cp.id=m.sender_channel_participant_id
		LEFT JOIN contacts pc ON pc.tenant_id=cp.tenant_id AND pc.id=cp.contact_id`

// MaskPhone keeps a phone recognisable without disclosing it: "+5511987654321" -> "+55 ••••• 4321". What a Hub agent (a third party attending the
// company) gets for the author of a group message; members of the company see the number. Too short to mask: "".
func MaskPhone(p string) string {
	digits := strings.TrimPrefix(strings.TrimSpace(p), "+")
	if len(digits) < 8 {
		return ""
	}
	for _, r := range digits {
		if r < '0' || r > '9' {
			return ""
		}
	}
	return "+" + digits[:2] + " ••••• " + digits[len(digits)-4:]
}

// mentionPattern matches a WhatsApp @mention as it arrives in a group message's own body text ("@<digits>",
// the raw id the provider renders a mention with — a phone number or, just as often, the digits of an opaque
// @lid). Never a telephone lookup: only ever matched against known channel_participants of THIS group's
// connection (participantMentionNames below), never guessed or dialed.
var mentionPattern = regexp.MustCompile(`@([0-9]{5,20})`)

// MentionNames builds the digits-of-the-raw-id -> resolved-name lookup ResolveMentions needs, for
// every participant ever seen on the group's own connection (never cross-connection, never cross-tenant).
// "Team alias wins" (cp.alias, then a linked contact's alias, then
// the provider's own display_name) — never the raw id itself, which is never served anywhere in this area.
func MentionNames(ctx context.Context, q platformdb.Querier, tenantID, connectionID uuid.UUID) (map[string]string, error) {
	rows, err := q.Query(ctx, `
		SELECT cp.external_participant_id, COALESCE(NULLIF(cp.alias, ''), NULLIF(ct.alias, ''), cp.display_name)
		FROM channel_participants cp
		LEFT JOIN contacts ct ON ct.tenant_id = cp.tenant_id AND ct.id = cp.contact_id
		WHERE cp.tenant_id = $1 AND cp.channel_connection_id = $2`, tenantID, connectionID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var externalID, name string
		if err := rows.Scan(&externalID, &name); err != nil {
			return nil, err
		}
		if digits := leadingDigits(externalID); digits != "" && name != "" {
			out[digits] = name
		}
	}
	return out, rows.Err()
}

func leadingDigits(s string) string {
	i := 0
	for i < len(s) && s[i] >= '0' && s[i] <= '9' {
		i++
	}
	return s[:i]
}

// ResolveMentions replaces "@<digits>" with "@<Nome>" for every digits sequence that matches a known
// participant of this group's own connection; anything else (an unknown id, a price, an order number) is
// left exactly as written — this only ever ADDS a readable name next to what the sender typed, never removes
// or guesses.
func ResolveMentions(body string, names map[string]string) string {
	if len(names) == 0 || !strings.Contains(body, "@") {
		return body
	}
	return mentionPattern.ReplaceAllStringFunc(body, func(m string) string {
		if name, ok := names[mentionPattern.FindStringSubmatch(m)[1]]; ok {
			return "@" + name
		}
		return m
	})
}

// MentionTarget is a person who can be mentioned ("@") in a message the team sends to a WhatsApp group: someone who already wrote in that
// group. ExternalID is the provider's own id and never leaves the server; the composer only ever sees ID and Name.
type MentionTarget struct {
	ID         uuid.UUID
	ExternalID string
	Name       string
}

// Digits is what a mention of this person looks like inside a message body ("@<digits>"), the form the provider itself uses.
func (t MentionTarget) Digits() string { return leadingDigits(t.ExternalID) }

// mentionableID: an id the provider accepts in a send's "mentions" (a WhatsApp account id, by number or opaque).
var mentionableID = regexp.MustCompile(`^[0-9]{5,20}@(lid|c\.us|s\.whatsapp\.net)$`)

// MaxMentions bounds the mentions of one message.
const MaxMentions = 20

// GroupMentionTargets lists who can be mentioned in a group's conversation: the participants of the group's own line who wrote in that
// group (in any attendance of it, or while it was only being read), named as the team sees them (same rule as MentionNames). Empty for a
// conversation that is not a group's. Read under the caller's row-level rules.
func GroupMentionTargets(ctx context.Context, q platformdb.Querier, tenantID, conversationID uuid.UUID) ([]MentionTarget, error) {
	rows, err := q.Query(ctx, `
		SELECT cp.id, cp.external_participant_id, COALESCE(NULLIF(cp.alias, ''), NULLIF(ct.alias, ''), cp.display_name)
		FROM conversations c
		JOIN channel_participants cp ON cp.tenant_id = c.tenant_id AND cp.channel_connection_id = c.channel_connection_id
		LEFT JOIN contacts ct ON ct.tenant_id = cp.tenant_id AND ct.id = cp.contact_id
		WHERE c.tenant_id = $1 AND c.id = $2 AND c.wa_group_id IS NOT NULL
		  AND (EXISTS (SELECT 1 FROM messages m
		               JOIN conversations gc ON gc.tenant_id = m.tenant_id AND gc.id = m.conversation_id
		               WHERE m.tenant_id = cp.tenant_id AND m.sender_channel_participant_id = cp.id AND gc.wa_group_id = c.wa_group_id)
		    OR EXISTS (SELECT 1 FROM wa_group_messages gm
		               WHERE gm.tenant_id = cp.tenant_id AND gm.group_id = c.wa_group_id AND gm.sender_channel_participant_id = cp.id))
		ORDER BY 3, 1`, tenantID, conversationID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []MentionTarget{}
	for rows.Next() {
		var t MentionTarget
		if err := rows.Scan(&t.ID, &t.ExternalID, &t.Name); err != nil {
			return nil, err
		}
		if strings.TrimSpace(t.Name) != "" && mentionableID.MatchString(t.ExternalID) {
			out = append(out, t)
		}
	}
	return out, rows.Err()
}

// MentionedIDs is the "mentions" a send carries: the provider id of every target whose "@<digits>" is written in the body, each once, in
// the order they appear, at most MaxMentions. A sequence of digits that is no target's is left as plain text.
func MentionedIDs(body string, targets []MentionTarget) []string {
	if len(targets) == 0 || !strings.Contains(body, "@") {
		return nil
	}
	byDigits := make(map[string]string, len(targets))
	for _, t := range targets {
		byDigits[t.Digits()] = t.ExternalID
	}
	var out []string
	seen := map[string]bool{}
	for _, m := range mentionPattern.FindAllStringSubmatch(body, -1) {
		if id, ok := byDigits[m[1]]; ok && !seen[id] && len(out) < MaxMentions {
			seen[id] = true
			out = append(out, id)
		}
	}
	return out
}
