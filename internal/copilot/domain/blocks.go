package domain

import "unicode/utf8"

// Block is one structured part of an assistant answer. The server builds blocks from what its own tools returned (a ticket, a list of tickets, the stored analysis of a
// file); the model never writes one and a block never carries HTML: every value is plain text of bounded size. The screen renders only the types below and ignores the rest.
type Block map[string]any

const (
	MaxBlocks      = 12
	maxBlockText   = 600
	maxBlockTicket = 10 // tickets in one ticket_list block
)

var mediaKinds = map[string]bool{"image": true, "audio": true, "document": true, "video": true}

func clipText(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	return string([]rune(s)[:n])
}

// TicketBlock describes one CRM ticket (what the screen needs to show and open it).
func TicketBlock(externalID, title, statusLabel, company string) Block {
	b := Block{"type": "ticket", "external_id": clipText(externalID, 20), "number": clipText(externalID, 20), "title": clipText(title, 160), "status_label": clipText(statusLabel, 40)}
	if company != "" {
		b["company"] = clipText(company, 80)
	}
	return b
}

// TicketListBlock groups up to maxBlockTicket tickets.
func TicketListBlock(items []Block) Block {
	if len(items) > maxBlockTicket {
		items = items[:maxBlockTicket]
	}
	out := make([]any, 0, len(items))
	for _, it := range items {
		out = append(out, map[string]any(it))
	}
	return Block{"type": "ticket_list", "items": out}
}

// MediaAnalysisBlock is the stored automatic reading of a file (transcript or description): an inference, never a verified fact.
func MediaAnalysisBlock(messageID, kind, text string) Block {
	if !mediaKinds[kind] {
		kind = "document"
	}
	return Block{"type": "media_analysis", "media_id": messageID, "kind": kind, "summary": clipText(text, 280), "transcript": clipText(text, maxBlockText), "uncertainty": "partial"}
}

func str(m map[string]any, k string, max int) (string, bool) {
	v, ok := m[k].(string)
	return v, ok && utf8.RuneCountInString(v) <= max
}

func validTicket(m map[string]any) bool {
	for _, f := range [][2]any{{"external_id", 20}, {"number", 20}, {"title", 160}, {"status_label", 40}} {
		if _, ok := str(m, f[0].(string), f[1].(int)); !ok {
			return false
		}
	}
	if v, present := m["company"]; present {
		if s, ok := v.(string); !ok || utf8.RuneCountInString(s) > 80 {
			return false
		}
	}
	return true
}

// ValidBlock reports whether a block follows the closed schema (type, fields, sizes). Used before storing and when reading what was stored.
func ValidBlock(b Block) bool {
	t, _ := b["type"].(string)
	switch t {
	case "ticket":
		return validTicket(b)
	case "ticket_list":
		items, ok := b["items"].([]any)
		if !ok || len(items) > maxBlockTicket {
			return false
		}
		for _, it := range items {
			m, ok := it.(map[string]any)
			if !ok || !validTicket(m) {
				return false
			}
		}
		return true
	case "media_analysis":
		kind, _ := str(b, "kind", 20)
		_, s1 := str(b, "summary", 280)
		_, s2 := str(b, "transcript", maxBlockText)
		_, s3 := str(b, "uncertainty", 20)
		_, s4 := str(b, "media_id", 64)
		return mediaKinds[kind] && s1 && s2 && s3 && s4
	}
	return false
}

// CleanBlocks keeps only valid blocks, at most MaxBlocks; never nil.
func CleanBlocks(in []Block) []Block {
	out := make([]Block, 0, len(in))
	for _, b := range in {
		if len(out) == MaxBlocks {
			break
		}
		if ValidBlock(b) {
			out = append(out, b)
		}
	}
	return out
}
