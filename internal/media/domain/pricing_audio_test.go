package domain

import "testing"

func TestAudioIsPricedByItsOwnRateAndTheWorstCaseCoversARealVoiceMessage(t *testing.T) {
	if got := EstimateAudioCostUSD("gemini-2.5-flash", 1_000_000, 0); got != 1.00 {
		t.Errorf("audio input = %v, want 1.00", got)
	}
	if got := EstimateAudioCostUSD("gemini-2.5-pro", 1_000_000, 0); got != 1.25 {
		t.Errorf("a model without an audio price uses the input price, got %v", got)
	}
	// one minute at 16 kbit/s = 120 000 bytes and 1920 tokens
	if WorstCaseAudioCostUSD("gemini-2.5-flash", 120_000, 0) < EstimateAudioCostUSD("gemini-2.5-flash", 1920, 0) {
		t.Error("the worst case is below the real cost")
	}
	for _, m := range []string{"gemini-2.5-flash", "gemini-2.5-pro", "gemini-3.6-flash", "gemini-3-flash-preview"} {
		if EstimateAudioCostUSD(m, 1000, 1000) > EstimateAudioCostUSD("modelo-desconhecido", 1000, 1000) {
			t.Errorf("an unknown model must cost at least as much as %s", m)
		}
	}
}
