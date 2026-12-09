package adapters

import "testing"

func TestSniffAgreesRefusesWhatTheBytesContradict(t *testing.T) {
	png := []byte("\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR")
	pdf := []byte("%PDF-1.7\n1 0 obj")
	jpg := []byte{0xFF, 0xD8, 0xFF, 0xE0, 0, 0x10, 'J', 'F', 'I', 'F'}
	html := []byte("<html><script>alert(1)</script></html>")
	text := []byte("MZ this is not audio, it is plain text pretending")
	cases := []struct {
		name     string
		recorded string
		head     []byte
		want     bool
	}{
		{"png is png", "image/png", png, true},
		{"pdf is pdf", "application/pdf", pdf, true},
		{"jpeg is jpeg", "image/jpeg", jpg, true},
		{"html recorded as image", "image/png", html, false},
		{"png recorded as pdf", "application/pdf", png, false},
		{"text recorded as flac", "audio/flac", text, false},
		{"text recorded as mp4 video", "video/mp4", text, false},
		{"jpeg recorded as png", "image/png", jpg, false},
	}
	for _, c := range cases {
		if got := sniffAgrees(c.recorded, c.head); got != c.want {
			t.Errorf("%s: sniffAgrees(%s)=%v, want %v", c.name, c.recorded, got, c.want)
		}
	}
}

func TestEveryShownMIMEMapsToAKindTheApplicationCaps(t *testing.T) {
	// a type the product shows must have a ceiling: otherwise it would be refused as too_large at the first byte, silently
	for mime, kind := range shownMIMEs {
		if capFor(kind) <= 0 {
			t.Errorf("%s (%s) has no size ceiling", mime, kind)
		}
	}
}
