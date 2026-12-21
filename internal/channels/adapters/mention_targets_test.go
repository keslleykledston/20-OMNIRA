package adapters

import (
	"reflect"
	"testing"
)

func TestMentionedIDs(t *testing.T) {
	targets := []MentionTarget{
		{ExternalID: "205200000000001@lid", Name: "Felipe"},
		{ExternalID: "5511912345678@c.us", Name: "Ana"},
	}
	cases := []struct {
		name, body string
		want       []string
	}{
		{"none", "bom dia a todos", nil},
		{"an e-mail is not a mention", "escreva para suporte@exemplo.com", nil},
		{"unknown digits stay text", "pedido @9876543210", nil},
		{"each once, in order", "@5511912345678 e @205200000000001, e de novo @5511912345678", []string{"5511912345678@c.us", "205200000000001@lid"}},
	}
	for _, c := range cases {
		if got := MentionedIDs(c.body, targets); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: got %v, want %v", c.name, got, c.want)
		}
	}
	if got := MentionedIDs("@205200000000001", nil); got != nil {
		t.Errorf("no targets: got %v", got)
	}
}
