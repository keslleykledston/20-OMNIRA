package adapters

import "testing"

// Pure decision tables (no database): migration 000208's storage rule and the administrator-action transitions.

func TestIntakeDecisionByReadingStateAndCapture(t *testing.T) {
	for _, tc := range []struct {
		name              string
		state             string
		known, capture    bool
		store, storeMedia bool
	}{
		{"enabled, capture off", readingEnabled, true, false, true, true},
		{"enabled, capture on", readingEnabled, true, true, true, true},
		{"excluded, capture off", readingExcluded, true, false, false, false},
		{"excluded, capture on: never stored", readingExcluded, true, true, false, false},
		{"pending, capture off: dropped as before", readingPending, true, false, false, false},
		{"pending, capture on: stored with media (nothing lost before classification)", readingPending, true, true, true, true},
		{"unknown, capture off: dropped as before", "", false, false, false, false},
		{"unknown, capture on: stored with media", "", false, true, true, true},
	} {
		store, media := intakeDecision(tc.state, tc.known, tc.capture)
		if store != tc.store || media != tc.storeMedia {
			t.Errorf("%s: store=%v media=%v, want %v %v", tc.name, store, media, tc.store, tc.storeMedia)
		}
	}
}

func TestNextReadingStateNeverReEnablesAnExcludedGroupBySideEffect(t *testing.T) {
	yes, no := true, false
	for _, tc := range []struct {
		name       string
		prev       string
		explicit   *bool
		classified bool
		want       string
	}{
		{"classify pending promotes", readingPending, nil, true, readingEnabled},
		{"classify excluded stays excluded", readingExcluded, nil, true, readingExcluded},
		{"classify enabled stays enabled", readingEnabled, nil, true, readingEnabled},
		{"no change keeps pending", readingPending, nil, false, readingPending},
		{"explicit enable of excluded", readingExcluded, &yes, false, readingEnabled},
		{"explicit disable of pending excludes", readingPending, &no, true, readingExcluded},
		{"explicit disable of enabled excludes", readingEnabled, &no, false, readingExcluded},
	} {
		if got := nextReadingState(tc.prev, tc.explicit, tc.classified); got != tc.want {
			t.Errorf("%s: got %s, want %s", tc.name, got, tc.want)
		}
	}
}
