package connectors

import "testing"

func TestValidWebURL(t *testing.T) {
	for in, want := range map[string]string{
		"https://crm.example.com":         "https://crm.example.com",
		"https://crm.example.com/":        "https://crm.example.com",
		" https://crm.example.com/app/ ":  "https://crm.example.com/app",
		"":                                "",
		"crm.example.com":                 "",
		"ftp://crm.example.com":           "",
		"https://user:pw@crm.example.com": "",
		"https://crm.example.com/?t=1":    "",
		"https://crm.example.com/#x":      "",
		"javascript:alert(1)":             "",
	} {
		if got := ValidWebURL(in); got != want {
			t.Errorf("ValidWebURL(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestK3GTicketURLOnlyWithTheConfiguredAddress(t *testing.T) {
	c := &K3GTicketingConnector{}
	if _, ok := c.TicketURL("123"); ok {
		t.Errorf("no web address configured: no link")
	}
	c.WithWebURL("not a url")
	if _, ok := c.TicketURL("123"); ok {
		t.Errorf("an unusable address must leave it unset")
	}
	c.WithWebURL("https://crm.example.com/")
	if u, ok := c.TicketURL("12 3/../x"); !ok || u != "https://crm.example.com/support/tickets/12%203%2F..%2Fx" {
		t.Errorf("url = %q %v (the id is escaped, never a path)", u, ok)
	}
	if _, ok := c.TicketURL(" "); ok {
		t.Errorf("an empty id has no page")
	}
}
