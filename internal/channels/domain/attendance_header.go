package domain

import (
	"strings"
	"unicode"
)

// E1.3 (docs/product/PILOT-K3G-E1-CABECALHO-DE-ATENDIMENTO.md): the attendance header a person's WhatsApp message leaves with.
//
//	*Keslley Santos*      <- who is attending, in WhatsApp bold
//	                      <- one blank line, so the name stands apart from the text
//	the text the person typed
//
// No company line: the customer already sees the contact under the name they saved. The message row keeps the typed text and a copy of the
// name (and of the company's line, stored but no longer sent); the header exists only in what the channel receives.
const (
	MaxAttendanceNameLength   = 40
	MaxAttendanceHeaderLength = 60
)

// CleanAttendanceName makes a name safe for the bold line: one line, no WhatsApp formatting character, at most 40 characters.
func CleanAttendanceName(s string) string { return cleanHeaderLine(s, MaxAttendanceNameLength) }

// CleanAttendanceHeader is the same cleaning for the company's line, at most 60 characters.
func CleanAttendanceHeader(s string) string { return cleanHeaderLine(s, MaxAttendanceHeaderLength) }

func cleanHeaderLine(s string, limit int) string {
	out := []rune(CleanAttendanceLine(s))
	if len(out) > limit {
		out = out[:limit]
	}
	return strings.TrimSpace(string(out))
}

// CleanAttendanceLine is the cleaning without the length limit (a form uses it to refuse a value that is too long instead of cutting it).
func CleanAttendanceLine(s string) string {
	var b strings.Builder
	for _, r := range s {
		switch {
		case r == '*' || r == '_' || r == '~' || r == '`':
			// dropped: inside "*name*" any of them would break or change the formatting of the line
		case unicode.IsSpace(r) || unicode.IsControl(r):
			b.WriteRune(' ') // a line break (or any other control) is at most a space
		default:
			b.WriteRune(r)
		}
	}
	return strings.Join(strings.Fields(b.String()), " ")
}

// WithAttendanceHeader is the text the channel receives. Without a name there is no header at all; the name is cleaned again here, so a
// stored value can never reach the channel unclean.
func WithAttendanceHeader(name, text string) string {
	name = CleanAttendanceName(name)
	if name == "" {
		return text
	}
	return "*" + name + "*\n\n" + text
}
