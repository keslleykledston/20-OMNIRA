package domain

import (
	"testing"
	"time"
)

func TestEvaluateSLA(t *testing.T) {
	at := func(h, m int) time.Time { return time.Date(2026, 12, 28, h, m, 0, 0, time.UTC) }
	due, risk := at(12, 0), at(11, 12)
	early, late := at(10, 0), at(12, 30)
	cases := []struct {
		name     string
		status   string
		resolved *time.Time
		now      time.Time
		want     SLAState
	}{
		{"working before the risk point", "open", nil, at(9, 0), SLAOK},
		{"exactly at the risk point", "investigating", nil, risk, SLAAtRisk},
		{"between risk and due", "waiting", nil, at(11, 59), SLAAtRisk},
		{"exactly at the due instant is still in time", "open", nil, due, SLAAtRisk},
		{"a minute after", "open", nil, at(12, 1), SLABreached},
		{"resolved in time stays ok however late we look", "resolved", &early, at(23, 0), SLAOK},
		{"resolved late stays breached", "resolved", &late, at(23, 0), SLABreached},
		{"closed in time", "closed", &early, at(23, 0), SLAOK},
		{"cancelled has no target", "cancelled", nil, at(23, 0), SLANone},
	}
	for _, c := range cases {
		if got := Evaluate(c.status, c.resolved, c.now, due, risk); got != c.want {
			t.Errorf("%s: got %s, want %s", c.name, got, c.want)
		}
	}
}
