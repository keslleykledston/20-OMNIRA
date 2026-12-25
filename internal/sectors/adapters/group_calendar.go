package adapters

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	platformdb "github.com/omnira/omnira/internal/platform/db"
	"github.com/omnira/omnira/internal/scheduling"
)

// The calendar a demand of a GROUP is counted on, for a caller that cannot read calendars (a Hub delegate; group-operations F8/B4). group_calendar_spec (migration 000257) hands
// over only the effective calendar of the queue of that group conversation, only to a caller of the company with group_case_subjects ON; everything else is "not found".

type groupCalendarDoc struct {
	None bool `json:"none"`
	scheduling.Spec
	Suspensions []struct {
		From time.Time `json:"from"`
		To   time.Time `json:"to"`
	} `json:"suspensions"`
}

// DueAfterForGroup is DueAfter for a queue the caller may not read the calendar of directly: wall-clock or business time on the calendar group_calendar_spec returns. ErrNotFound
// when the function answers nothing (the caller is no member/delegate of the company, the switch is off, or the queue is not this conversation's).
func DueAfterForGroup(ctx context.Context, q platformdb.Querier, tenant, conversation, queueID uuid.UUID, from time.Time, d time.Duration, business bool) (time.Time, error) {
	var raw []byte
	err := q.QueryRow(ctx, `SELECT group_calendar_spec($1,$2,$3)`, tenant, conversation, queueID).Scan(&raw)
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && len(raw) == 0) {
		return time.Time{}, ErrNotFound
	}
	if err != nil {
		return time.Time{}, err
	}
	var doc groupCalendarDoc
	if err := json.Unmarshal(raw, &doc); err != nil {
		return time.Time{}, err
	}
	if !business || doc.None {
		return from.Add(d), nil
	}
	s, err := doc.Spec.Schedule()
	if err != nil {
		return time.Time{}, err
	}
	for _, sp := range doc.Suspensions {
		s.Suspensions = append(s.Suspensions, scheduling.Suspension{From: sp.From, To: sp.To})
	}
	if err := s.Validate(); err != nil {
		return time.Time{}, err
	}
	due, found, err := s.AddBusiness(from, d)
	if err != nil {
		return time.Time{}, err
	}
	if !found {
		return from.Add(scheduling.Horizon), nil
	}
	return due, nil
}
