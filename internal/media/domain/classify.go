// Package domain holds the pure rules for inbound media (ADR-0016): what a file really is, whether it is
// allowed at all, and the limits it must respect. Nothing here touches the network, disk or database.
package domain

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"image"
	"image/gif"
	"image/jpeg"
	"image/png"
	"regexp"
	"unicode/utf8"
)

// Kind is derived from the real bytes, never from the declared mime type or file name.
type Kind string

const (
	KindImage    Kind = "image"
	KindAudio    Kind = "audio"
	KindVideo    Kind = "video"
	KindDocument Kind = "document"
)

// Limits approved by the owner (ADR-0016, decision 7). Duration limits (audio 10 min, video 2 min) are
// enforced where the media is decoded (M2 and M7), not here.
const (
	MaxBytes       = 25 << 20
	MaxImagePixels = 12_000_000
	maxTextBytes   = 1 << 20
	headerWindow   = 4096
)

// Reasons are stable identifiers stored in message_media.reason and shown to operators.
const (
	ReasonEmpty            = "empty"
	ReasonTooLarge         = "too_large"
	ReasonTypeNotAllowed   = "type_not_allowed"
	ReasonArchive          = "archive_not_allowed"
	ReasonExecutable       = "executable_not_allowed"
	ReasonActiveContent    = "active_content"
	ReasonPolyglot         = "polyglot"
	ReasonImageTooLarge    = "image_too_large"
	ReasonImageUnreadable  = "image_unreadable"
	ReasonPDFActiveContent = "pdf_active_content"
	ReasonDeclaredMismatch = "declared_type_mismatch"
	// ReasonImageFormat: a HEIC/HEIF/AVIF photo. It shares the MP4 container, so it needs its own name: it is neither a video nor a lie.
	ReasonImageFormat = "image_format_not_supported"
)

// Rejection is a deliberate refusal: the file is never stored, scanned further, served or sent to a model.
type Rejection struct{ Reason string }

func (r *Rejection) Error() string { return "media rejected: " + r.Reason }

// IsRejection reports whether err is a Rejection and returns its reason.
func IsRejection(err error) (string, bool) {
	var rej *Rejection
	if errors.As(err, &rej) {
		return rej.Reason, true
	}
	return "", false
}

func reject(reason string) error { return &Rejection{Reason: reason} }

// Result is what the bytes really are.
type Result struct {
	Kind Kind
	Mime string
}

// Classify decides what data is by its content and refuses everything outside the allow-list. declaredMime
// is only used to catch a lie (an "image" that is really something else); it never grants a type.
func Classify(data []byte, declaredMime string) (Result, error) {
	if len(data) == 0 {
		return Result{}, reject(ReasonEmpty)
	}
	if len(data) > MaxBytes {
		return Result{}, reject(ReasonTooLarge)
	}

	// Things that must never be accepted, whatever they claim to be.
	if reason := forbiddenSignature(data); reason != "" {
		return Result{}, reject(reason)
	}

	if isHEIFImage(data) {
		return Result{}, reject(ReasonImageFormat)
	}
	res, ok := sniff(data)
	if !ok {
		return Result{}, reject(ReasonTypeNotAllowed)
	}

	if mismatch(declaredMime, res.Kind) {
		return Result{}, reject(ReasonDeclaredMismatch)
	}

	switch res.Kind {
	case KindImage:
		if containsActiveMarkup(data) {
			return Result{}, reject(ReasonPolyglot)
		}
		if err := checkImageDimensions(data, res.Mime); err != nil {
			return Result{}, err
		}
	case KindDocument:
		if res.Mime == "application/pdf" {
			if hasPDFActiveContent(data) {
				return Result{}, reject(ReasonPDFActiveContent)
			}
		}
	}
	return res, nil
}

// forbiddenSignature recognises containers and executables. Office documents (OOXML are ZIPs; legacy ones are
// OLE2) land here on purpose: v1 refuses them (ADR-0016, decision 6).
func forbiddenSignature(data []byte) string {
	switch {
	case bytes.HasPrefix(data, []byte("PK\x03\x04")), bytes.HasPrefix(data, []byte("PK\x05\x06")), bytes.HasPrefix(data, []byte("PK\x07\x08")),
		bytes.HasPrefix(data, []byte("Rar!\x1a\x07")), bytes.HasPrefix(data, []byte("7z\xbc\xaf\x27\x1c")),
		bytes.HasPrefix(data, []byte{0x1f, 0x8b}), bytes.HasPrefix(data, []byte("BZh")), bytes.HasPrefix(data, []byte{0xfd, '7', 'z', 'X', 'Z', 0}),
		bytes.HasPrefix(data, []byte{0xd0, 0xcf, 0x11, 0xe0, 0xa1, 0xb1, 0x1a, 0xe1}):
		return ReasonArchive
	case bytes.HasPrefix(data, []byte("MZ")), bytes.HasPrefix(data, []byte("\x7fELF")), bytes.HasPrefix(data, []byte("#!")),
		bytes.HasPrefix(data, []byte{0xfe, 0xed, 0xfa, 0xce}), bytes.HasPrefix(data, []byte{0xfe, 0xed, 0xfa, 0xcf}),
		bytes.HasPrefix(data, []byte{0xce, 0xfa, 0xed, 0xfe}), bytes.HasPrefix(data, []byte{0xcf, 0xfa, 0xed, 0xfe}),
		bytes.HasPrefix(data, []byte{0xca, 0xfe, 0xba, 0xbe}), bytes.HasPrefix(data, []byte("\x00asm")):
		return ReasonExecutable
	}
	head := data
	if len(head) > headerWindow {
		head = head[:headerWindow]
	}
	trimmed := bytes.TrimLeft(bytes.TrimPrefix(head, []byte{0xEF, 0xBB, 0xBF}), " \t\r\n")
	lower := bytes.ToLower(trimmed)
	for _, prefix := range []string{"<!doctype", "<html", "<svg", "<?xml", "<script", "<?php", "<body", "<iframe", "<head"} {
		if bytes.HasPrefix(lower, []byte(prefix)) {
			return ReasonActiveContent
		}
	}
	return ""
}

// isHEIFImage recognises the still-image brands of the ISO container (HEIC, HEIF, AVIF), which sniff would otherwise take for an MP4.
func isHEIFImage(data []byte) bool {
	if len(data) < 12 || !bytes.Equal(data[4:8], []byte("ftyp")) {
		return false
	}
	switch string(data[8:12]) {
	case "heic", "heix", "heim", "heis", "hevc", "hevx", "mif1", "msf1", "heif", "avif", "avis":
		return true
	}
	return false
}

func sniff(data []byte) (Result, bool) {
	switch {
	case bytes.HasPrefix(data, []byte{0xff, 0xd8, 0xff}):
		return Result{KindImage, "image/jpeg"}, true
	case bytes.HasPrefix(data, []byte("\x89PNG\r\n\x1a\n")):
		return Result{KindImage, "image/png"}, true
	case bytes.HasPrefix(data, []byte("GIF87a")), bytes.HasPrefix(data, []byte("GIF89a")):
		return Result{KindImage, "image/gif"}, true
	case len(data) >= 12 && bytes.Equal(data[0:4], []byte("RIFF")) && bytes.Equal(data[8:12], []byte("WEBP")):
		return Result{KindImage, "image/webp"}, true
	case len(data) >= 12 && bytes.Equal(data[0:4], []byte("RIFF")) && bytes.Equal(data[8:12], []byte("WAVE")):
		return Result{KindAudio, "audio/wav"}, true
	case bytes.HasPrefix(data, []byte("OggS")):
		return Result{KindAudio, "audio/ogg"}, true
	case bytes.HasPrefix(data, []byte("ID3")), isMPEGAudioFrame(data):
		return Result{KindAudio, "audio/mpeg"}, true
	case bytes.HasPrefix(data, []byte("#!AMR")):
		return Result{KindAudio, "audio/amr"}, true
	case bytes.HasPrefix(data, []byte("fLaC")):
		return Result{KindAudio, "audio/flac"}, true
	case len(data) >= 12 && bytes.Equal(data[4:8], []byte("ftyp")):
		return classifyFtyp(data[8:12]), true
	case bytes.HasPrefix(data, []byte{0x1a, 0x45, 0xdf, 0xa3}):
		return Result{KindVideo, "video/webm"}, true
	case bytes.HasPrefix(data, []byte("%PDF-")):
		return Result{KindDocument, "application/pdf"}, true
	case isPlainText(data):
		return Result{KindDocument, "text/plain"}, true
	}
	return Result{}, false
}

// AllowedMime says whether mime is one of the real types the pipeline can produce (what sniff returns). Whoever hands a stored file to a third party
// (the CRM ticket attachments) refuses anything outside this list, whatever the row claims.
func AllowedMime(mime string) bool {
	switch mime {
	case "image/jpeg", "image/png", "image/gif", "image/webp",
		"audio/wav", "audio/ogg", "audio/mpeg", "audio/amr", "audio/flac", "audio/mp4",
		"video/webm", "video/mp4", "video/quicktime",
		"application/pdf", "text/plain":
		return true
	}
	return false
}

// classifyFtyp separates ISO-BMFF audio (M4A/AAC voice notes) from video by the major brand.
func classifyFtyp(brand []byte) Result {
	switch string(brand) {
	case "M4A ", "M4B ", "M4P ":
		return Result{KindAudio, "audio/mp4"}
	case "qt  ":
		return Result{KindVideo, "video/quicktime"}
	}
	return Result{KindVideo, "video/mp4"}
}

func isMPEGAudioFrame(data []byte) bool {
	return len(data) >= 3 && data[0] == 0xff && data[1]&0xe0 == 0xe0 && data[1]&0x18 != 0x08 && data[1]&0x06 != 0
}

// isPlainText accepts only small, valid UTF-8 without control bytes. Anything that starts like markup or a
// script was already refused by forbiddenSignature.
func isPlainText(data []byte) bool {
	if len(data) > maxTextBytes || !utf8.Valid(data) {
		return false
	}
	for _, b := range data {
		if b == 0 || (b < 0x20 && b != '\n' && b != '\r' && b != '\t') {
			return false
		}
	}
	return true
}

// mismatch catches a declared type that contradicts the real one, e.g. "image/jpeg" that is a PDF. An
// empty or generic declaration is not a mismatch (WhatsApp often sends application/octet-stream).
func mismatch(declared string, real Kind) bool {
	d := declared
	for i := 0; i < len(d); i++ {
		if d[i] == ';' {
			d = d[:i]
			break
		}
	}
	var declaredKind Kind
	switch {
	case len(d) > 6 && d[:6] == "image/":
		declaredKind = KindImage
	case len(d) > 6 && d[:6] == "audio/":
		declaredKind = KindAudio
	case len(d) > 6 && d[:6] == "video/":
		declaredKind = KindVideo
	default:
		return false
	}
	// A WhatsApp voice note is audio/ogg; some clients label an MP4 audio track as video/mp4.
	if declaredKind == KindVideo && real == KindAudio {
		return false
	}
	return declaredKind != real
}

var activeMarkup = [][]byte{[]byte("<script"), []byte("<?php"), []byte("<%@"), []byte("<iframe"), []byte("javascript:")}

// containsActiveMarkup flags raster images that also carry script/web-shell markup (a classic polyglot).
func containsActiveMarkup(data []byte) bool {
	lower := bytes.ToLower(data)
	for _, m := range activeMarkup {
		if bytes.Contains(lower, m) {
			return true
		}
	}
	return false
}

// pdfActive holds the long name tokens: a coincidence in compressed binary data is practically impossible (>= 7 bytes), so a plain
// substring match is exact enough. The two short, ambiguous keys (/JS and the "/J#" escape stem) are matched by pdfJSKey and pdfEscapedStem.
var pdfActive = [][]byte{[]byte("/JavaScript"), []byte("/Launch"), []byte("/EmbeddedFile"), []byte("/RichMedia"), []byte("/SubmitForm")}

const pdfWS = `[\x00\t\n\f\r ]`

var (
	// pdfJSKey is the /JS action key with its value: a literal string "(", a hex string "<" or an indirect reference "N G R". The bare
	// three bytes "/JS" occur by chance in compressed streams (about one in 16 million positions, so roughly one large PDF in three),
	// which refused legitimate documents; requiring the value that a real /JS entry must carry makes that coincidence negligible.
	pdfJSKey = regexp.MustCompile(`/JS` + pdfWS + `*(?:\(|<|[0-9]+` + pdfWS + `+[0-9]+` + pdfWS + `+R)`)
	// pdfEscapedStem is a "/J#" name whose #xx escape did not decode (the decodable ones are handled by unescapePDFNames): it must look
	// like a name (3-14 printable characters ended by a PDF delimiter) to count, again to avoid matching binary noise.
	pdfEscapedStem = regexp.MustCompile(`/J#[\x21-\x7e]{3,14}[\x00\t\n\f\r /<>\[\]()]`)
)

// hasPDFActiveContent refuses PDFs that can run code, launch programs or carry attachments. Name tokens can be
// obfuscated with #xx escapes, so any escaped name token in the dangerous family also counts.
func hasPDFActiveContent(data []byte) bool {
	data = unescapePDFNames(data)
	for _, token := range pdfActive {
		if bytes.Contains(data, token) {
			return true
		}
	}
	return pdfJSKey.Match(data) || pdfEscapedStem.Match(data) || bytes.Contains(data, []byte("/Java#")) || bytes.Contains(data, []byte("/Launc#"))
}

// unescapePDFNames resolves #xx escapes (PDF 1.2 name syntax) so "/J#61vaScript" is seen as "/JavaScript". Applied to the whole file: the
// worst case is a false positive on binary data that happens to form a complete active-content token after unescaping.
func unescapePDFNames(data []byte) []byte {
	if !bytes.Contains(data, []byte("#")) {
		return data
	}
	out := make([]byte, 0, len(data))
	for i := 0; i < len(data); i++ {
		if data[i] == '#' && i+2 < len(data) {
			if hi, ok1 := hexVal(data[i+1]); ok1 {
				if lo, ok2 := hexVal(data[i+2]); ok2 {
					out = append(out, hi<<4|lo)
					i += 2
					continue
				}
			}
		}
		out = append(out, data[i])
	}
	return out
}

func hexVal(c byte) (byte, bool) {
	switch {
	case c >= '0' && c <= '9':
		return c - '0', true
	case c >= 'a' && c <= 'f':
		return c - 'a' + 10, true
	case c >= 'A' && c <= 'F':
		return c - 'A' + 10, true
	}
	return 0, false
}

// checkImageDimensions refuses decompression bombs by reading only the header.
func checkImageDimensions(data []byte, mime string) error {
	var w, h int
	switch mime {
	case "image/webp":
		var ok bool
		w, h, ok = webpDimensions(data)
		if !ok {
			return reject(ReasonImageUnreadable)
		}
	default:
		cfg, err := decodeConfig(data, mime)
		if err != nil {
			return reject(ReasonImageUnreadable)
		}
		w, h = cfg.Width, cfg.Height
	}
	if w <= 0 || h <= 0 {
		return reject(ReasonImageUnreadable)
	}
	if int64(w)*int64(h) > MaxImagePixels {
		return reject(ReasonImageTooLarge)
	}
	return nil
}

func decodeConfig(data []byte, mime string) (image.Config, error) {
	r := bytes.NewReader(data)
	switch mime {
	case "image/jpeg":
		return jpeg.DecodeConfig(r)
	case "image/png":
		return png.DecodeConfig(r)
	case "image/gif":
		return gif.DecodeConfig(r)
	}
	return image.Config{}, fmt.Errorf("unsupported image type %s", mime)
}

// webpDimensions reads the canvas size from the VP8 / VP8L / VP8X chunk header.
func webpDimensions(data []byte) (int, int, bool) {
	if len(data) < 30 {
		return 0, 0, false
	}
	switch string(data[12:16]) {
	case "VP8 ":
		if len(data) < 30 || data[23] != 0x9d || data[24] != 0x01 || data[25] != 0x2a {
			return 0, 0, false
		}
		return int(binary.LittleEndian.Uint16(data[26:28]) & 0x3fff), int(binary.LittleEndian.Uint16(data[28:30]) & 0x3fff), true
	case "VP8L":
		if data[20] != 0x2f {
			return 0, 0, false
		}
		bits := binary.LittleEndian.Uint32(data[21:25])
		return int(bits&0x3fff) + 1, int((bits>>14)&0x3fff) + 1, true
	case "VP8X":
		w := int(data[24]) | int(data[25])<<8 | int(data[26])<<16
		h := int(data[27]) | int(data[28])<<8 | int(data[29])<<16
		return w + 1, h + 1, true
	}
	return 0, 0, false
}
