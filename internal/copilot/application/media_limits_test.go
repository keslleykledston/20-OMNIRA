package application

import (
	"strings"
	"testing"

	"github.com/google/uuid"
)

// CP.08 item 9: the limits of what the model may look at are configurable; the file above the limit is not lost (the answer is told so), and no configuration may exceed
// what the provider request carries.
func TestMediaLimitsAreValidatedAndConfigurable(t *testing.T) {
	defer func() { _ = SetMediaLimits(DefaultMediaLimits()) }()
	if got := MediaCap("audio"); got != 4<<20 {
		t.Fatalf("default audio ceiling = %d", got)
	}
	l := DefaultMediaLimits()
	l.AudioBytes = 2 << 20
	if err := SetMediaLimits(l); err != nil {
		t.Fatal(err)
	}
	if got := MediaCap("audio"); got != 2<<20 {
		t.Fatalf("configured audio ceiling = %d", got)
	}
	for name, mutate := range map[string]func(*MediaLimits){
		"zero image":      func(x *MediaLimits) { x.ImageBytes = 0 },
		"video over cap":  func(x *MediaLimits) { x.VideoBytes = ProviderMediaCeiling + 1 },
		"answer over cap": func(x *MediaLimits) { x.AnswerBytes = 64 << 20 },
		"no files":        func(x *MediaLimits) { x.Files = 0 },
		"too many files":  func(x *MediaLimits) { x.Files = 9 },
		"negative pdf":    func(x *MediaLimits) { x.PDFBytes = -1 },
	} {
		bad := DefaultMediaLimits()
		mutate(&bad)
		if SetMediaLimits(bad) == nil {
			t.Fatalf("%s must be refused", name)
		}
	}
	if got := MediaCap("audio"); got != 2<<20 {
		t.Fatalf("a refused set must leave the previous limits in force, got %d", got)
	}
	if MediaCap("exe") != 0 {
		t.Fatal("an unknown kind has no ceiling (never shown)")
	}
}

func TestAFileAboveTheConfiguredLimitIsRefusedWithAWarningAndNothingReachesTheModel(t *testing.T) {
	defer func() { _ = SetMediaLimits(DefaultMediaLimits()) }()
	l := DefaultMediaLimits()
	l.AudioBytes = 1 << 10 // 1 KiB: the clip below is above it
	if err := SetMediaLimits(l); err != nil {
		t.Fatal(err)
	}
	id := uuid.New()
	clip := &MediaBlob{MessageID: id, Kind: "audio", MIME: "audio/mpeg", Data: make([]byte, 4<<10)}
	chat, _ := mediaAsk(t, &fakeBackend{media: map[uuid.UUID]*MediaBlob{id: clip}}, call("inspect_media", `{"message_id":"`+id.String()+`"}`))
	results := ""
	for _, tr := range chat.reqs[1].Turns {
		if len(tr.Media) != 0 {
			t.Fatal("a file above the configured ceiling must not be shown to the model")
		}
		for _, r := range tr.Results {
			results += string(r.Content)
		}
	}
	if !strings.Contains(results, "too_large") || !strings.Contains(results, "continua na conversa") {
		t.Fatalf("the model must be told the file stays available to the agent and why it was not read: %s", results)
	}
	// and with the ceiling raised the same file is shown (the limit is what decides, not a constant)
	l.AudioBytes = 8 << 10
	if err := SetMediaLimits(l); err != nil {
		t.Fatal(err)
	}
	chat, _ = mediaAsk(t, &fakeBackend{media: map[uuid.UUID]*MediaBlob{id: clip}}, call("inspect_media", `{"message_id":"`+id.String()+`"}`))
	shown := 0
	for _, tr := range chat.reqs[1].Turns {
		shown += len(tr.Media)
	}
	if shown != 1 {
		t.Fatalf("with the ceiling raised the clip must be shown once, got %d", shown)
	}
}
