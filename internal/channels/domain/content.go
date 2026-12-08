package domain

import (
	"errors"
	"fmt"
	"math"
	"net/url"
	"strings"
	"unicode"
)

// ContentKind é o tipo de uma mensagem do cliente que não é texto nem mídia. Cada valor é também um message_type
// aceito pela tabela messages (migration 000224); a UI mostra "o cliente enviou …" a partir dele.
type ContentKind string

const (
	ContentLocation    ContentKind = "location"
	ContentContact     ContentKind = "contact"
	ContentPoll        ContentKind = "poll"
	ContentUnsupported ContentKind = "unsupported"
)

// ErrUnresolvedSender: o provedor identificou o remetente só por um id opaco (ex.: "…@lid" do WhatsApp sem SenderAlt) que
// nenhum participante conhecido desta conexão liga a um contato. A mensagem não entra numa conversa (inventar um telefone
// criaria um contato com identidade falsa); a ingestão guarda o evento para deduplicação e alerta.
var ErrUnresolvedSender = errors.New("inbound: sender identified only by an unknown opaque id")

// UnsupportedText é o aviso guardado na conversa quando o cliente mandou algo que o OMNIRA não consegue mostrar.
const UnsupportedText = "O cliente enviou um conteúdo não suportado — veja no celular."

const (
	maxFieldRunes   = 300
	maxContentRunes = 4000
	maxContacts     = 10
	maxPhones       = 5
	maxPollOptions  = 20
)

// LocationText representa uma localização: nome, endereço, coordenadas e um link de mapa. Coordenadas fora da faixa
// válida são omitidas (sem link). Devolve "" quando não sobra nada.
func LocationText(lat, lng float64, hasCoords bool, name, address string) string {
	var lines []string
	if n := CleanField(name); n != "" {
		lines = append(lines, n)
	}
	if a := CleanField(address); a != "" {
		lines = append(lines, a)
	}
	if hasCoords && validCoords(lat, lng) {
		coords := fmt.Sprintf("%.6f,%.6f", lat, lng)
		lines = append(lines, coords, "https://www.google.com/maps/search/?api=1&query="+url.QueryEscape(coords))
	}
	return clip(strings.Join(lines, "\n"))
}

func validCoords(lat, lng float64) bool {
	if math.IsNaN(lat) || math.IsNaN(lng) || math.IsInf(lat, 0) || math.IsInf(lng, 0) {
		return false
	}
	return lat >= -90 && lat <= 90 && lng >= -180 && lng <= 180 && !(lat == 0 && lng == 0)
}

// SharedContact é um contato que o cliente compartilhou (cartão de visita).
type SharedContact struct {
	Name   string
	Phones []string
}

// ContactsText representa contatos compartilhados: um bloco "nome" + "Telefone: …" por contato.
func ContactsText(contacts []SharedContact) string {
	var blocks []string
	for _, c := range contacts {
		if len(blocks) == maxContacts {
			break
		}
		var lines []string
		if n := CleanField(c.Name); n != "" {
			lines = append(lines, n)
		}
		phones := 0
		for _, p := range c.Phones {
			if p = CleanField(p); p != "" && phones < maxPhones {
				lines = append(lines, "Telefone: "+p)
				phones++
			}
		}
		if len(lines) > 0 {
			blocks = append(blocks, strings.Join(lines, "\n"))
		}
	}
	return clip(strings.Join(blocks, "\n\n"))
}

// PollText representa uma enquete: a pergunta e uma linha "• opção" por opção.
func PollText(question string, options []string) string {
	var lines []string
	if q := CleanField(question); q != "" {
		lines = append(lines, q)
	}
	n := 0
	for _, o := range options {
		if o = CleanField(o); o != "" && n < maxPollOptions {
			lines = append(lines, "• "+o)
			n++
		}
	}
	return clip(strings.Join(lines, "\n"))
}

// ParseVCard extrai nome (FN, senão N) e telefones (TEL) de um vCard. O resto do cartão é ignorado.
func ParseVCard(card string) SharedContact {
	var c SharedContact
	var n string
	// "folding": uma linha que começa com espaço/tab continua a anterior
	raw := strings.Split(strings.ReplaceAll(card, "\r\n", "\n"), "\n")
	var lines []string
	for _, l := range raw {
		if (strings.HasPrefix(l, " ") || strings.HasPrefix(l, "\t")) && len(lines) > 0 {
			lines[len(lines)-1] += l[1:]
			continue
		}
		lines = append(lines, l)
	}
	for _, l := range lines {
		key, value, ok := strings.Cut(l, ":")
		if !ok {
			continue
		}
		prop := strings.ToUpper(key)
		if i := strings.IndexByte(prop, ';'); i >= 0 {
			prop = prop[:i]
		}
		if i := strings.LastIndexByte(prop, '.'); i >= 0 { // "item1.TEL"
			prop = prop[i+1:]
		}
		switch prop {
		case "FN":
			c.Name = vcardUnescape(value)
		case "N":
			n = strings.TrimSpace(strings.Join(strings.Fields(strings.ReplaceAll(vcardUnescape(value), ";", " ")), " "))
		case "TEL":
			if v := strings.TrimSpace(value); v != "" {
				c.Phones = append(c.Phones, v)
			}
		}
	}
	if strings.TrimSpace(c.Name) == "" {
		c.Name = n
	}
	return c
}

func vcardUnescape(s string) string {
	return strings.NewReplacer(`\,`, ",", `\;`, ";", `\n`, " ", `\N`, " ", `\\`, `\`).Replace(s)
}

// CleanField deixa um valor livre do remetente apto para exibição: sem controles, espaços colapsados, tamanho limitado.
func CleanField(s string) string {
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, s)
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > maxFieldRunes {
		s = string(r[:maxFieldRunes])
	}
	return s
}

func clip(s string) string {
	if r := []rune(s); len(r) > maxContentRunes {
		return string(r[:maxContentRunes])
	}
	return s
}
