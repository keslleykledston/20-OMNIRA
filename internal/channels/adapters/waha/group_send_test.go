package waha_test

// ADR-0061 G2b: a WhatsApp group is addressed by its own chat id ("...@g.us", never a phone), a quote goes as WAHA's reply_to (the quoted
// message's full serialized id), and files reach the group through the same endpoints as a 1:1 conversation.

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"testing"

	"github.com/omnira/omnira/internal/channels/domain"
	"github.com/omnira/omnira/internal/channels/ports"
)

const groupChat = "120363000000000077@g.us"

func TestSendTextToAGroupAddressesTheGroupAndQuotes(t *testing.T) {
	var path string
	var body map[string]any
	p, conn := mediaProvider(t, func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		path = r.URL.Path
		_ = json.Unmarshal(b, &body)
		_, _ = w.Write([]byte(`{"id":"true_` + groupChat + `_RSV1_5511999990000@c.us"}`))
	})
	quoted := "false_" + groupChat + "_AAA_5511912345678@c.us"
	res, err := p.SendText(context.Background(), conn, domain.OutboundTextMessage{
		ProviderChatID: groupChat, Text: "bom dia, grupo", IdempotencyKey: "RSV1", ReplyToProviderMessageID: quoted})
	if err != nil || res.ProviderMessageID != "true_"+groupChat+"_RSV1_5511999990000@c.us" {
		t.Fatalf("res=%+v err=%v", res, err)
	}
	if path != "/api/sendText" || body["chatId"] != groupChat || body["reply_to"] != quoted || body["id"] != "RSV1" || body["text"] != "bom dia, grupo" {
		t.Fatalf("path=%s body=%v", path, body)
	}

	// without a quote there is no reply_to at all
	body = nil
	if _, err := p.SendText(context.Background(), conn, domain.OutboundTextMessage{ProviderChatID: groupChat, Text: "oi", IdempotencyKey: "RSV1"}); err != nil {
		t.Fatal(err)
	}
	if _, has := body["reply_to"]; has {
		t.Fatalf("reply_to sent without a quote: %v", body)
	}
	// a malformed stored id is dropped, the message still goes
	body = nil
	if _, err := p.SendText(context.Background(), conn, domain.OutboundTextMessage{ProviderChatID: groupChat, Text: "oi", IdempotencyKey: "RSV1",
		ReplyToProviderMessageID: "bad id with spaces"}); err != nil {
		t.Fatal(err)
	}
	if _, has := body["reply_to"]; has {
		t.Fatalf("a malformed quote reached WAHA: %v", body)
	}
}

func TestSendToAGroupNeedsAGroupAddress(t *testing.T) {
	p, conn := mediaProvider(t, func(w http.ResponseWriter, r *http.Request) { t.Error("provider must not be called") })
	for name, chat := range map[string]string{"no address": "", "a person's lid without phone": "12345678901@lid", "malformed group": "abc@g.us"} {
		if _, err := p.SendText(context.Background(), conn, domain.OutboundTextMessage{ProviderChatID: chat, Text: "oi", IdempotencyKey: "RSV1"}); !errors.Is(err, ports.ErrPermanent) {
			t.Errorf("text %s: %v", name, err)
		}
		if _, err := p.SendMedia(context.Background(), conn, domain.OutboundMediaMessage{ProviderChatID: chat, Kind: domain.MediaKindImage, Mime: "image/png", Data: []byte("x")}); !errors.Is(err, ports.ErrPermanent) {
			t.Errorf("media %s: %v", name, err)
		}
	}
}

func TestSendMediaToAGroupUsesTheSameEndpointsAndQuotes(t *testing.T) {
	quoted := "false_" + groupChat + "_BBB_5511912345678@c.us"
	for _, tc := range []struct{ kind, mime, endpoint string }{
		{"image", "image/jpeg", "/api/sendImage"},
		{"audio", "audio/ogg", "/api/sendVoice"},
		{"document", "application/pdf", "/api/sendFile"},
		{"video", "video/mp4", "/api/sendVideo"},
	} {
		var path string
		var body map[string]any
		p, conn := mediaProvider(t, func(w http.ResponseWriter, r *http.Request) {
			b, _ := io.ReadAll(r.Body)
			path = r.URL.Path
			_ = json.Unmarshal(b, &body)
			_, _ = w.Write([]byte(`{"id":"true_` + groupChat + `_M1_5511999990000@c.us"}`))
		})
		res, err := p.SendMedia(context.Background(), conn, domain.OutboundMediaMessage{ProviderChatID: groupChat, Kind: domain.MediaKind(tc.kind),
			Mime: tc.mime, FileName: "f", Data: []byte("bytes"), Caption: "legenda", ReplyToProviderMessageID: quoted})
		if err != nil || res.ProviderMessageID == "" {
			t.Fatalf("%s: %+v %v", tc.kind, res, err)
		}
		if path != tc.endpoint || body["chatId"] != groupChat || body["reply_to"] != quoted {
			t.Errorf("%s: path=%s body chatId=%v reply_to=%v", tc.kind, path, body["chatId"], body["reply_to"])
		}
	}
}
