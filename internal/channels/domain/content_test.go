package domain

import (
	"strings"
	"testing"
)

func TestLocationTextDropsInvalidCoordinates(t *testing.T) {
	for _, c := range [][2]float64{{91, 0}, {0, 181}, {0, 0}} {
		if got := LocationText(c[0], c[1], true, "", ""); got != "" {
			t.Errorf("%v: %q, want nothing (no name, no valid coordinates)", c, got)
		}
	}
	if got := LocationText(1, 2, false, "Loja\u0000\nCentro", ""); got != "Loja Centro" {
		t.Errorf("name cleaned: %q", got)
	}
}

func TestParseVCardNameFallbackFoldingAndLimits(t *testing.T) {
	c := ParseVCard("BEGIN:VCARD\r\nN:Lima;Ana;;;\r\nTEL;TYPE=CELL:+55 11\r\n  91234-5678\r\nEND:VCARD")
	if c.Name != "Lima Ana" || len(c.Phones) != 1 || c.Phones[0] != "+55 11 91234-5678" {
		t.Fatalf("%+v", c)
	}
	many := SharedContact{Name: "X", Phones: []string{"1", "2", "3", "4", "5", "6", "7"}}
	if n := strings.Count(ContactsText([]SharedContact{many}), "Telefone:"); n != maxPhones {
		t.Fatalf("phones kept: %d", n)
	}
	if got := PollText(strings.Repeat("a", 1000), nil); len([]rune(got)) != maxFieldRunes {
		t.Fatalf("question not limited: %d", len([]rune(got)))
	}
}
