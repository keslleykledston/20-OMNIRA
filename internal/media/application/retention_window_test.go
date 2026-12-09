package application_test

import (
	"testing"
	"time"

	mediaapp "github.com/omnira/omnira/internal/media/application"
	retentiondomain "github.com/omnira/omnira/internal/retention/domain"
)

// The fixed window of the media sweeps is what the administrative screen tells the administrator while the sweeps do not follow the policy: the two numbers
// must never drift apart (CP.02).
func TestLegacyMediaWindowMatchesWhatTheRetentionScreenTells(t *testing.T) {
	if got, want := mediaapp.DefaultConfig().Retention, time.Duration(retentiondomain.LegacyMediaDays)*24*time.Hour; got != want {
		t.Fatalf("media sweep window %v != the %d days the retention screen announces", got, retentiondomain.LegacyMediaDays)
	}
}
