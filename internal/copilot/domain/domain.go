// Package domain: the OMNIRA Copilot, the agent's PRIVATE assistant for one conversation (docs/product/COPILOT-WORKSPACE-API-CONTRACT.md §3).
// The model has no authority: it may only ASK for read tools (run by the server, scoped to the conversation, as the agent) and PROPOSE actions
// (rows that only a person's confirmation can move on). Nothing here knows a provider.
package domain

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
)

// Trust says how much the agent may lean on a source. The server assigns it from where the data came from, never the model.
type Trust string

const (
	TrustProven      Trust = "proven"      // read from OMNIRA's own records or the CRM now
	TrustReported    Trust = "reported"    // what the customer said (a message)
	TrustInference   Trust = "inference"   // produced by a machine (transcription, image reading, summary)
	TrustSuggestion  Trust = "suggestion"  // a proposal of the assistant
	TrustUnavailable Trust = "unavailable" // looked for and not found / not reachable
)

// SourceKind: what a source points at.
type SourceKind string

const (
	SourceMessage SourceKind = "message"
	SourceTicket  SourceKind = "ticket"
	SourceMedia   SourceKind = "media"
	SourceContext SourceKind = "context"
)

// Source is something the assistant really consulted in this answer. Ref is an id that exists in OMNIRA/CRM; the model can only cite what the tools returned.
type Source struct {
	Kind        SourceKind `json:"kind"`
	Ref         string     `json:"ref"`
	Label       string     `json:"label"`
	ConsultedAt time.Time  `json:"consulted_at"`
	Trust       Trust      `json:"trust"`
}

// Key is the citation key the model writes as [[ref:kind:id]].
func (s Source) Key() string { return string(s.Kind) + ":" + s.Ref }

// Uncertainty of an answer.
type Uncertainty string

const (
	UncertaintyNone         Uncertainty = "none"
	UncertaintyPartial      Uncertainty = "partial"
	UncertaintyInsufficient Uncertainty = "insufficient"
)

type Role string

const (
	RoleUser      Role = "user"
	RoleAssistant Role = "assistant"
)

type Message struct {
	ID          uuid.UUID   `json:"id"`
	Role        Role        `json:"role"`
	Text        string      `json:"text"`
	Sources     []Source    `json:"sources"`
	Uncertainty Uncertainty `json:"uncertainty"`
	CompanyID   string      `json:"company_id,omitempty"`
	CreatedAt   time.Time   `json:"created_at"`
	// Blocks: structured parts the server built from its tools' results (domain.CleanBlocks); empty on user messages and older rows.
	Blocks []Block `json:"blocks"`
}

type Session struct {
	ID             uuid.UUID
	TenantID       uuid.UUID
	UserID         uuid.UUID
	ConversationID uuid.UUID
	CompanyID      string
}

// citation matches [[ref:kind:id]] in an answer; ids are the plain identifiers OMNIRA and the CRM use. The kind also accepts underscores and capitals so a marker the
// model writes with a TOOL name as the kind (real Gemini wrote [[ref:get_recent_messages:12]]) is still recognised, counted as invalid and stripped, never left raw in the text.
var citation = regexp.MustCompile(`\[\[ref:([A-Za-z_]+):([A-Za-z0-9._\-]{1,64})\]\]`)

// markerOpen starts every candidate marker. scanMarkers walks a text ONCE (linear) and calls fn for each candidate: a CLOSED one ("[[ref:" ... "]]" with no other "[[ref:" in between,
// any content, any length) or an OPEN one (a "[[ref:" that never closes before the next "[[ref:" or the end: only the token and the run of id characters after it, never the text that
// follows). The strict `citation` pattern VALIDATES a closed one; whatever is not valid is counted and removed, so no marker of any shape is left in a text a person (or the customer) reads.
const markerOpen = "[[ref:"

func scanMarkers(s string, fn func(marker string, closed bool) string) string {
	var out strings.Builder
	pos := 0
	for {
		a := strings.Index(s[pos:], markerOpen)
		if a < 0 {
			break
		}
		a += pos
		out.WriteString(s[pos:a])
		rest := s[a+len(markerOpen):]
		next := strings.Index(rest, markerOpen)
		closeAt := strings.Index(rest, "]]")
		if closeAt >= 0 && (next < 0 || closeAt < next) {
			end := a + len(markerOpen) + closeAt + 2
			out.WriteString(fn(s[a:end], true))
			pos = end
			continue
		}
		// open marker: the token plus the identifier characters glued to it
		end := a + len(markerOpen)
		for end < len(s) && (s[end] == ':' || s[end] == '.' || s[end] == '_' || s[end] == '-' || s[end] == '/' || s[end] >= '0' && s[end] <= '9' || s[end] >= 'a' && s[end] <= 'z' || s[end] >= 'A' && s[end] <= 'Z') {
			end++
		}
		out.WriteString(fn(s[a:end], false))
		pos = end
	}
	out.WriteString(s[pos:])
	return out.String()
}

// ResolveCitations keeps only the citations the answer's tools really returned: it strips every [[ref:...]] marker from the text, and returns the text, the
// sources cited (in order of first citation, de-duplicated) and the count of markers that pointed at nothing consulted or were malformed (a hallucinated reference is dropped,
// never shown). Consulted is keyed by Source.Key().
func ResolveCitations(text string, consulted map[string]Source) (clean string, cited []Source, invalid int) {
	seen := map[string]bool{}
	clean = scanMarkers(text, func(m string, closed bool) string {
		sub := citation.FindStringSubmatch(m)
		if !closed || sub == nil {
			invalid++
			return ""
		}
		key := sub[1] + ":" + sub[2]
		src, ok := consulted[key]
		if !ok {
			invalid++
			return ""
		}
		if !seen[key] {
			seen[key] = true
			cited = append(cited, src)
		}
		return ""
	})
	// removing a marker can JOIN the text around it into a new one ("[[re[[ref:x]]f:ticket:1]]"): whatever such a pass leaves is forged by the joining, never a citation. Each pass removes at least
	// one "[[ref:", so this ends.
	// The tidy-up can join text as well ("[[re([[ref:x]])f:ticket:1]]" -> "[[re()f..." -> "[[ref:ticket:1]]"), so it runs INSIDE the loop and the loop only ends on a text that stays free of the token
	// after the tidy-up. Every pass that finds the token shortens the text, so this ends.
	clean = tidyAfterCitations(clean)
	for strings.Contains(clean, markerOpen) {
		clean = scanMarkers(clean, func(string, bool) string { invalid++; return "" })
		clean = tidyAfterCitations(clean)
	}
	return clean, cited, invalid
}

// dbmClaim matches a stated comparison of two optical powers in the same sentence: "<x> dBm ... (acima|abaixo) do limite de <y> dBm". Both numbers are structured in the
// text, so the claim can be CHECKED instead of trusted: dBm values are negative and a more negative one is LOWER (-31 dBm is below -27 dBm).
// dbmValue: a measurement written as a number followed by dBm.
var dbmValue = regexp.MustCompile(`(?i)\d\s*dBm`)

var dbmClaim = regexp.MustCompile(`(?i)([-−–]?\d+(?:[.,]\d+)?)(\s*dBm[^.\n;\d]{0,60}?\b)(acima|abaixo)(\s+d[oae]s?\s+(?:limite|patamar|alarme|limiar)(?:\s+de\s+alarme)?(?:\s+de|\s*:)?\s*)([-−–]?\d+(?:[.,]\d+)?)(\s*dBm)`)

// FixOpticalPowerComparisons corrects a wrong "acima/abaixo" between two dBm values written in the same clause (real Gemini wrote "-31 dBm, acima do limite de -27 dBm"). It only
// touches a clause where both numbers parse, NO other number sits between the first value and the comparison (so "antes -31 dBm e agora -25 dBm, acima do limite" is left alone), and the stated direction contradicts them; everything else is left exactly as written. No diagnosis is made here.
// clauseStart is the index where the clause that holds s[at] begins: after the previous sentence end. A "." is a sentence end only when a space or the end of text follows it (so
// the decimal point of "1.2" or "-31.2" is not one); ";", "!", "?" and a line break always are.
func clauseStart(s string, at int) int {
	for i := at - 1; i >= 0; i-- {
		switch s[i] {
		case ';', '!', '?', '\n':
			return i + 1
		case '.':
			if i+1 >= len(s) || s[i+1] == ' ' || s[i+1] == '\t' {
				return i + 1
			}
		}
	}
	return 0
}

func FixOpticalPowerComparisons(s string) string {
	if !strings.Contains(strings.ToLower(s), "dbm") {
		return s
	}
	num := func(v string) (float64, bool) {
		f, err := strconv.ParseFloat(strings.NewReplacer(",", ".", "−", "-", "–", "-").Replace(v), 64)
		return f, err == nil
	}
	var out strings.Builder
	last := 0
	for _, loc := range dbmClaim.FindAllStringSubmatchIndex(s, -1) {
		start, end := loc[0], loc[1]
		// the clause before the first value (back to the previous . ; or line break) must hold no other measurement: "antes -31 dBm e agora -25 dBm, a primeira ficou abaixo..." is ambiguous, left alone
		cs := clauseStart(s, start)
		if dbmValue.MatchString(s[cs:start]) {
			continue
		}
		m := s[start:end]
		g := dbmClaim.FindStringSubmatch(m)
		x, ok1 := num(g[1])
		y, ok2 := num(g[5])
		if !ok1 || !ok2 || x == y {
			continue
		}
		saysAbove := strings.EqualFold(g[3], "acima")
		if saysAbove == (x > y) {
			continue
		}
		word := "acima"
		if saysAbove {
			word = "abaixo"
		}
		if g[3] != strings.ToLower(g[3]) { // keep a capitalised word capitalised
			word = strings.ToUpper(word[:1]) + word[1:]
		}
		out.WriteString(s[last:start])
		out.WriteString(g[1] + g[2] + word + g[4] + g[5] + g[6])
		last = end
	}
	out.WriteString(s[last:])
	return out.String()
}

// StripCitationMarkers removes every [[ref:...]] marker from a text the model wrote for a HUMAN or the customer (a reply draft, a note, a ticket text): those texts
// carry no sources, so a marker would reach the composer (and the customer) verbatim.
func StripCitationMarkers(s string) string {
	if !strings.Contains(s, "[[ref:") {
		return s
	}
	s = tidyAfterCitations(s)
	for strings.Contains(s, markerOpen) { // see ResolveCitations: a removal or the tidy-up can join the text into a new marker
		s = tidyAfterCitations(scanMarkers(s, func(string, bool) string { return "" }))
	}
	return s
}

var (
	multiSpace      = regexp.MustCompile(`[ \t]{2,}`)
	spaceBeforePunc = regexp.MustCompile(`[ \t]+([,.;:!?])`)
	danglingPunc    = regexp.MustCompile(`([,;:])(\s*[,;:.])+`)
	emptyParens     = regexp.MustCompile(`\(\s*\)`)
)

// tidyAfterCitations repairs what removing a marker leaves behind: double spaces, a space before punctuation, empty parentheses and ", ." runs.
func tidyAfterCitations(s string) string {
	s = emptyParens.ReplaceAllString(s, "")
	s = multiSpace.ReplaceAllString(s, " ")
	s = spaceBeforePunc.ReplaceAllString(s, "$1")
	s = danglingPunc.ReplaceAllStringFunc(s, func(m string) string {
		if strings.HasSuffix(m, ".") {
			return "."
		}
		return m[:1]
	})
	return strings.TrimSpace(s)
}

// ---- proposals ----

type ProposalKind string

const (
	ProposalReplyDraft     ProposalKind = "reply_draft"
	ProposalInternalNote   ProposalKind = "internal_note"
	ProposalNewDemand      ProposalKind = "new_demand"
	ProposalNewTicket      ProposalKind = "new_ticket"
	ProposalTicketFollowup ProposalKind = "ticket_followup"
	ProposalTicketStatus   ProposalKind = "ticket_status"
	ProposalLinkTicket     ProposalKind = "link_ticket"
)

type ProposalState string

const (
	ProposalProposed  ProposalState = "proposed"
	ProposalConfirmed ProposalState = "confirmed"
	ProposalExecuting ProposalState = "executing"
	ProposalDone      ProposalState = "done"
	ProposalCancelled ProposalState = "cancelled"
	ProposalExpired   ProposalState = "expired"
	ProposalUncertain ProposalState = "uncertain"
	ProposalFailed    ProposalState = "failed"
)

// ProposalTTL: a proposal not confirmed in this time expires (the context it was prepared for has moved on).
const ProposalTTL = 30 * time.Minute

type Proposal struct {
	ID          uuid.UUID       `json:"id"`
	Kind        ProposalKind    `json:"kind"`
	State       ProposalState   `json:"state"`
	CompanyID   string          `json:"company_id,omitempty"`
	Summary     string          `json:"summary"`
	Payload     json.RawMessage `json:"payload"`
	PayloadHash string          `json:"payload_hash"`
	Visibility  string          `json:"visibility,omitempty"`
	ExpiresAt   time.Time       `json:"expires_at"`
	CreatedAt   time.Time       `json:"created_at"`
	Error       string          `json:"error,omitempty"`
	// ErrorCode is the closed reason of a failed or uncertain execution (see FailureCodes): what the screen maps to a plain-language state and a safe next step. Empty on proposals
	// that did not fail (and on rows written before CP.09, whose Error text is all there is).
	ErrorCode string `json:"error_code,omitempty"`
}

// FailureCodes: why a confirmed proposal did not end well. A closed set, so the screen never has to read the Portuguese text to decide what to say or whether to offer a retry.
var FailureCodes = map[string]bool{
	"not_permitted":     true, // the person (or the Hub grant) lacks the permission the action needs
	"not_assigned":      true, // the attendance is not held by the person confirming (assume it first)
	"ticket_not_active": true, // not the attendance's active ticket any more
	"ticket_not_found":  true, // the CRM does not know the ticket (any more) or it is not the company's
	"company_mismatch":  true, // the company is not one of this attendance's
	"crm_unavailable":   true, // the CRM could not be reached; nothing was written
	"crm_rejected":      true, // the CRM refused the write; nothing was written
	"invalid":           true, // the proposal content is not acceptable
	"uncertain":         true, // the write may or may not have happened: check the CRM, never repeat by itself
	"failed":            true, // anything else
}

// EncodeFailure stores a failure code together with its text in the proposal's single error column ("[code] text"); the column is bounded (300), so the text is clipped.
func EncodeFailure(code, msg string) string {
	if !FailureCodes[code] {
		code = "failed"
	}
	if r := []rune(msg); len(r) > 250 {
		msg = string(r[:250])
	}
	return "[" + code + "] " + msg
}

// SplitFailure is the inverse of EncodeFailure; text without a known prefix (older rows) comes back as ("", text).
func SplitFailure(stored string) (code, msg string) {
	if strings.HasPrefix(stored, "[") {
		if end := strings.Index(stored, "] "); end > 1 && FailureCodes[stored[1:end]] {
			return stored[1:end], stored[end+2:]
		}
	}
	return "", stored
}

var (
	ErrInvalidPayload = errors.New("copilot: invalid proposal payload")
	ticketIDPattern   = regexp.MustCompile(`^[0-9]{1,12}$`)
)

// canonical returns the payload as sorted-key compact JSON so the same content always hashes the same.
func canonical(raw json.RawMessage) ([]byte, error) {
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		return nil, ErrInvalidPayload
	}
	return json.Marshal(v) // encoding/json sorts map keys
}

// Hash binds a confirmation to the exact content: kind, company, visibility and the canonical payload.
func Hash(kind ProposalKind, companyID, visibility string, payload json.RawMessage) (string, error) {
	c, err := canonical(payload)
	if err != nil {
		return "", err
	}
	h := sha256.New()
	for _, part := range []string{string(kind), companyID, visibility} {
		h.Write([]byte(part))
		h.Write([]byte{0})
	}
	h.Write(c)
	return hex.EncodeToString(h.Sum(nil)), nil
}

type payloadSpec struct {
	required []string
	allowed  []string
}

var specs = map[ProposalKind]payloadSpec{
	ProposalReplyDraft:     {required: []string{"text"}, allowed: []string{"text"}},
	ProposalInternalNote:   {required: []string{"text"}, allowed: []string{"text"}},
	ProposalNewDemand:      {required: []string{"title"}, allowed: []string{"title", "description"}},
	ProposalNewTicket:      {required: []string{"subject", "description"}, allowed: []string{"subject", "description", "message_ids"}},
	ProposalTicketFollowup: {required: []string{"external_ticket_id", "text", "private"}, allowed: []string{"external_ticket_id", "text", "private", "message_ids"}},
	ProposalTicketStatus:   {required: []string{"external_ticket_id", "status_code"}, allowed: []string{"external_ticket_id", "status_code"}},
	ProposalLinkTicket:     {required: []string{"external_ticket_id"}, allowed: []string{"external_ticket_id"}},
}

// ValidatePayload checks the payload of a proposal strictly: known kind, only the allowed keys, the required ones present with the right shape and size.
// Free text is bounded; ids are plain identifiers; the status is one of the K3G codes. The model's output is data until it passes here.
func ValidatePayload(kind ProposalKind, raw json.RawMessage) error {
	spec, ok := specs[kind]
	if !ok {
		return ErrInvalidPayload
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal(raw, &m); err != nil {
		return ErrInvalidPayload
	}
	allowed := map[string]bool{}
	for _, k := range spec.allowed {
		allowed[k] = true
	}
	for k := range m {
		if !allowed[k] {
			return ErrInvalidPayload
		}
	}
	for _, k := range spec.required {
		if _, ok := m[k]; !ok {
			return ErrInvalidPayload
		}
	}
	str := func(k string, max int, mustHave bool) bool {
		v, ok := m[k]
		if !ok {
			return !mustHave
		}
		var s string
		if json.Unmarshal(v, &s) != nil {
			return false
		}
		s = strings.TrimSpace(s)
		return (!mustHave || s != "") && len([]rune(s)) <= max
	}
	req := map[string]bool{}
	for _, k := range spec.required {
		req[k] = true
	}
	for _, k := range []string{"text", "description", "title", "subject"} {
		max := 4000
		if k == "title" || k == "subject" {
			max = 200
		}
		if !str(k, max, req[k]) {
			return ErrInvalidPayload
		}
	}
	if v, ok := m["external_ticket_id"]; ok {
		var s string
		if json.Unmarshal(v, &s) != nil || !ticketIDPattern.MatchString(s) {
			return ErrInvalidPayload
		}
	}
	if v, ok := m["status_code"]; ok {
		var s string
		if json.Unmarshal(v, &s) != nil || len(s) != 1 || s[0] < '1' || s[0] > '6' {
			return ErrInvalidPayload
		}
	}
	if v, ok := m["private"]; ok {
		var b bool
		if json.Unmarshal(v, &b) != nil {
			return ErrInvalidPayload
		}
	}
	if v, ok := m["message_ids"]; ok {
		var ids []uuid.UUID
		if json.Unmarshal(v, &ids) != nil || len(ids) > 20 {
			return ErrInvalidPayload
		}
	}
	return nil
}

// CRMWrite: whether the kind changes something in the CRM (needs the company and a ticket check at confirmation).
func (k ProposalKind) CRMWrite() bool {
	switch k {
	case ProposalNewTicket, ProposalTicketFollowup, ProposalTicketStatus, ProposalLinkTicket:
		return true
	}
	return false
}

// SortSources orders sources by kind then ref, for stable output.
func SortSources(s []Source) {
	sort.SliceStable(s, func(i, j int) bool { return s[i].Key() < s[j].Key() })
}

// Summarize is the one-line TITLE of a proposal, built by the server from its payload (never taken from the model, and rebuilt on every edit), so what a
// person reads in the card can never differ from what is executed. The body is shown in full by the client next to it.
func Summarize(kind ProposalKind, payload json.RawMessage) string {
	var m map[string]any
	_ = json.Unmarshal(payload, &m)
	str := func(k string) string { s, _ := m[k].(string); return s }
	short := func(s string) string {
		r := []rune(strings.Join(strings.Fields(s), " "))
		if len(r) > 80 {
			return string(r[:80]) + "…"
		}
		return string(r)
	}
	switch kind {
	case ProposalReplyDraft:
		return "Rascunho de resposta ao cliente"
	case ProposalInternalNote:
		return "Nota interna do OMNIRA"
	case ProposalNewTicket:
		return "Novo chamado: " + short(str("subject"))
	case ProposalTicketFollowup:
		vis := "público (o cliente pode ver)"
		if p, _ := m["private"].(bool); p {
			vis = "privado (interno)"
		}
		return "Follow-up " + vis + " no chamado #" + str("external_ticket_id")
	case ProposalTicketStatus:
		return "Status do chamado #" + str("external_ticket_id") + " → " + str("status_code")
	case ProposalLinkTicket:
		return "Vincular o chamado #" + str("external_ticket_id")
	}
	return string(kind)
}
