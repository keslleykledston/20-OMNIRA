package domain

import "strings"

// ModelPrice is US$ per million tokens. These are ESTIMATES used by the budget guard, not billing: the provider's
// invoice is the source of truth. An unknown model is priced like the most expensive one, so the guard errs on the safe side.
// AudioPerM is the price of audio input, which some models charge above text and images (0 = the same as InputPerM).
type ModelPrice struct{ InputPerM, OutputPerM, AudioPerM float64 }

var modelPrices = map[string]ModelPrice{
	"gemini-2.5-flash-lite":  {0.10, 0.40, 0.30},
	"gemini-2.5-flash":       {0.30, 2.50, 1.00},
	"gemini-2.5-pro":         {1.25, 10.00, 0},
	"gemini-3.1-flash-lite":  {0.25, 1.50, 0.50},
	"gemini-3-flash-preview": {0.50, 3.00, 1.00},
	"gemini-3.5-flash-lite":  {0.30, 2.50, 1.00},
	// the price from 2027-01-01 (half of it until then): the guard must not start undercounting on that day
	"gemini-3.6-flash": {1.50, 7.50, 0},
	"gemini-3.8-flash": {1.50, 7.50, 0},
}

var unknownModelPrice = ModelPrice{1.50, 10.00, 3.00}

func PriceOf(model string) ModelPrice {
	if p, ok := modelPrices[strings.ToLower(strings.TrimSpace(model))]; ok {
		return p
	}
	return unknownModelPrice
}

// EstimateCostUSD converts the provider's reported usage into dollars.
func EstimateCostUSD(model string, inputTokens, outputTokens int) float64 {
	p := PriceOf(model)
	return (float64(inputTokens)*p.InputPerM + float64(outputTokens)*p.OutputPerM) / 1_000_000
}

// WorstCaseCostUSD bounds one call before it is made: a generous input (a long PDF) plus the full output allowance.
func WorstCaseCostUSD(model string, maxOutputTokens int) float64 {
	const worstInputTokens = 30000
	return EstimateCostUSD(model, worstInputTokens, maxOutputTokens)
}

// VisionMimeAllowed: what the external model is allowed to receive. GIF and anything else stay local.
func VisionMimeAllowed(mime string) bool {
	switch strings.ToLower(mime) {
	case "image/jpeg", "image/png", "image/webp", "application/pdf":
		return true
	}
	return false
}

// VisionKindFor maps a cleared attachment to the derived-text kind ("" when it must not be sent).
func VisionKindFor(mime string) string {
	switch strings.ToLower(mime) {
	case "image/jpeg", "image/png", "image/webp":
		return "description"
	case "application/pdf":
		return "document_text"
	}
	return ""
}

// EstimateAudioCostUSD is EstimateCostUSD for a call whose input is audio.
func EstimateAudioCostUSD(model string, inputTokens, outputTokens int) float64 {
	p := PriceOf(model)
	in := p.InputPerM
	if p.AudioPerM > in {
		in = p.AudioPerM
	}
	return (float64(inputTokens)*in + float64(outputTokens)*p.OutputPerM) / 1_000_000
}

// WorstCaseAudioCostUSD bounds one transcription before it is made. The duration is not known (nothing here parses the file), so it is
// taken from the size at 8 kbit/s, well below what WhatsApp records at: the estimate errs on the long side.
func WorstCaseAudioCostUSD(model string, sizeBytes, maxOutputTokens int) float64 {
	const tokensPerSecond, bytesPerSecond, instructions = 32, 1000, 1000
	return EstimateAudioCostUSD(model, sizeBytes/bytesPerSecond*tokensPerSecond+instructions, maxOutputTokens)
}

// ExternalAudioMime maps a cleared audio type to the name the external model accepts ("" when it does not accept it: AMR).
func ExternalAudioMime(mime string) string {
	switch m := strings.ToLower(mime); m {
	case "audio/ogg", "audio/mpeg", "audio/wav", "audio/flac":
		return m
	case "audio/mp4":
		return "audio/m4a"
	}
	return ""
}

// MaxExternalMediaBytes is the largest file that fits inline in one request to the external model (~20 MB once base64'd).
const MaxExternalMediaBytes = 18 << 20

// MaxTranscriptTokens is the output allowance of one external transcription (the stored text is capped at 20 000 characters anyway).
const MaxTranscriptTokens = 8192
