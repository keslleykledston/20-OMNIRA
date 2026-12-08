package application

// Homologation recipient guard (docs/ops/GROUP-ATTENDANCE-WAHA-HOMOLOGATION.md). OMNIRA_OUTBOUND_RECIPIENT_ALLOWLIST, when set, is
// the complete list of addresses the worker may send to; anything else is refused HERE, in ChannelService — the one exit every send
// path reaches (agent reply, Hub delegated reply, flows/automation, automatic notices, reminders, copilot-suggested replies via the
// messages queue, and the group SLA alert) — before the provider is called. Unset/blank = no guard (current behavior).
//
// Matching is strict, fail-closed: every address the message carries (provider chat id AND E.164, when both are present) must be on
// the list, because the provider may use either. Logs and metrics carry only the address kind and its last 4 digits.

import (
	"context"
	"fmt"
	"log"
	"regexp"
	"strings"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"

	"github.com/omnira/omnira/internal/channels/ports"
)

var (
	allowE164Pattern  = regexp.MustCompile(`^\+?[1-9][0-9]{7,14}$`)
	allowGroupPattern = regexp.MustCompile(`^[0-9]{5,20}(-[0-9]{1,20})?@g\.us$`)
	allowPhonePattern = regexp.MustCompile(`^([1-9][0-9]{7,14})@(c\.us|s\.whatsapp\.net)$`)
	allowLIDPattern   = regexp.MustCompile(`^[0-9]{5,20}@lid$`)
)

// RecipientAllowlist is the parsed OMNIRA_OUTBOUND_RECIPIENT_ALLOWLIST. A nil *RecipientAllowlist allows everything.
type RecipientAllowlist struct {
	keys    map[string]struct{}
	blocked metric.Int64Counter
}

// ParseRecipientAllowlist parses a comma/semicolon/space/tab separated list of E.164 phones ("+5511..."), phone chat ids
// ("5511...@c.us" / "@s.whatsapp.net"), LIDs ("...@lid") and group ids ("...@g.us"). Blank returns (nil, nil): no guard. Any entry
// that is none of these is an error — a typo must not silently become "nothing allowed" or, worse, be ignored. A line break is an
// error too: env readers (docker inspect, KEY=VALUE files, the preflight) disagree on multi-line values, so the value must be one line
// for the preflight to see exactly the list the worker enforces.
func ParseRecipientAllowlist(raw string) (*RecipientAllowlist, error) {
	if strings.ContainsAny(raw, "\n\r") {
		return nil, fmt.Errorf("OMNIRA_OUTBOUND_RECIPIENT_ALLOWLIST: must be a single line (separate entries with commas)")
	}
	fields := strings.FieldsFunc(raw, func(r rune) bool { return r == ',' || r == ';' || r == ' ' || r == '\t' })
	if len(fields) == 0 {
		return nil, nil
	}
	a := &RecipientAllowlist{keys: make(map[string]struct{}, len(fields))}
	for i, f := range fields {
		key, ok := recipientKey(f)
		if !ok {
			return nil, fmt.Errorf("OMNIRA_OUTBOUND_RECIPIENT_ALLOWLIST: entry #%d is not an E.164 phone, @c.us/@s.whatsapp.net, @lid or @g.us id", i+1)
		}
		a.keys[key] = struct{}{}
	}
	a.blocked, _ = otel.Meter("omnira/channels").Int64Counter("channel_outbound_recipient_blocked_total")
	return a, nil
}

// recipientKey normalizes one address; phones in any accepted form collapse to "+<digits>".
func recipientKey(s string) (string, bool) {
	s = strings.ToLower(strings.TrimSpace(s))
	switch {
	case allowGroupPattern.MatchString(s), allowLIDPattern.MatchString(s):
		return s, true
	case allowPhonePattern.MatchString(s):
		return "+" + allowPhonePattern.FindStringSubmatch(s)[1], true
	case allowE164Pattern.MatchString(s):
		return "+" + strings.TrimPrefix(s, "+"), true
	}
	return "", false
}

// Len is the number of distinct entries.
func (a *RecipientAllowlist) Len() int {
	if a == nil {
		return 0
	}
	return len(a.keys)
}

// Allows reports whether a message addressed by (toE164, providerChatID) may go out. Nil list: always true.
func (a *RecipientAllowlist) Allows(toE164, providerChatID string) bool {
	if a == nil {
		return true
	}
	seen := false
	for _, addr := range []string{providerChatID, toE164} {
		if strings.TrimSpace(addr) == "" {
			continue
		}
		seen = true
		key, ok := recipientKey(addr)
		if !ok {
			return false
		}
		if _, listed := a.keys[key]; !listed {
			return false
		}
	}
	return seen
}

// check refuses with ports.ErrRecipientNotAllowed (log + metric, no full address) when the list is set and the address is not on it.
func (a *RecipientAllowlist) check(ctx context.Context, operation, connID, toE164, providerChatID string) error {
	if a.Allows(toE164, providerChatID) {
		return nil
	}
	kind, hint := recipientHint(toE164, providerChatID)
	if a.blocked != nil {
		a.blocked.Add(ctx, 1, metric.WithAttributes(attribute.String("operation", operation), attribute.String("recipient_kind", kind)))
	}
	log.Printf("channel: outbound recipient refused by OMNIRA_OUTBOUND_RECIPIENT_ALLOWLIST operation=%s connection_id=%s recipient_kind=%s recipient_hint=%s",
		operation, connID, kind, hint)
	return ports.ErrRecipientNotAllowed
}

// recipientHint: the address kind and "…" + its last 4 digits — enough to tell test addresses apart in a log, never the whole number.
func recipientHint(toE164, providerChatID string) (kind, hint string) {
	addr := strings.ToLower(strings.TrimSpace(providerChatID))
	switch {
	case strings.HasSuffix(addr, "@g.us"):
		kind = "group"
	case strings.HasSuffix(addr, "@lid"):
		kind = "lid"
	case addr != "":
		kind = "phone_chat"
	case strings.TrimSpace(toE164) != "":
		kind, addr = "phone", toE164
	default:
		return "none", "-"
	}
	digits := strings.Map(func(r rune) rune {
		if r >= '0' && r <= '9' {
			return r
		}
		return -1
	}, strings.SplitN(addr, "@", 2)[0])
	if len(digits) > 4 {
		digits = digits[len(digits)-4:]
	}
	return kind, "…" + digits
}

// WithRecipientAllowlist installs the guard (nil = none). Wired once at worker start-up from the env.
func (s *ChannelService) WithRecipientAllowlist(a *RecipientAllowlist) *ChannelService {
	s.allowlist = a
	return s
}
