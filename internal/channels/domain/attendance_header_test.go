package domain

import (
	"strings"
	"testing"
)

func TestCleanAttendanceName(t *testing.T) {
	for in, want := range map[string]string{
		"Keslley Santos":               "Keslley Santos",
		"  *Keslley*  _Santos_ ":       "Keslley Santos",
		"Kes~lley `Santos`":            "Keslley Santos",
		"Keslley\nSantos\r\n\tNOC":     "Keslley Santos NOC",
		"_*~`":                         "",
		strings.Repeat("ã", 45):        strings.Repeat("ã", 40),
		strings.Repeat("a", 39) + " b": strings.Repeat("a", 39), // the cut never leaves a trailing space
	} {
		if got := CleanAttendanceName(in); got != want {
			t.Errorf("CleanAttendanceName(%q) = %q, want %q", in, got, want)
		}
	}
	if got := CleanAttendanceHeader(strings.Repeat("x", 70)); len(got) != 60 {
		t.Errorf("header limit: %d", len(got))
	}
}

func TestWithAttendanceHeader(t *testing.T) {
	cases := []struct{ name, text, want string }{
		{"Keslley Santos", "já estamos verificando", "*Keslley Santos*\n\njá estamos verificando"},
		{"Keslley Santos", "oi\ntudo bem?", "*Keslley Santos*\n\noi\ntudo bem?"},
		{"", "sem nome não há cabeçalho", "sem nome não há cabeçalho"},
		{"_*~`", "nome só de símbolos não deixa cabeçalho", "nome só de símbolos não deixa cabeçalho"},
		{"_Keslley_ *Santos*", "x", "*Keslley Santos*\n\nx"},
	}
	for _, c := range cases {
		if got := WithAttendanceHeader(c.name, c.text); got != c.want {
			t.Errorf("WithAttendanceHeader(%q,%q) = %q, want %q", c.name, c.text, got, c.want)
		}
	}
}
