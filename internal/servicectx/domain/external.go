package domain

import (
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
)

// StatusClass is the ERP's own status normalized to a few classes the rules of this module can use (an order "done" is a fact; the ERP's label stays in
// ExternalStatus). The ERP is the authority: this is a projection.
type StatusClass string

const (
	StatusOpen       StatusClass = "open"
	StatusInProgress StatusClass = "in_progress"
	StatusDone       StatusClass = "done"
	StatusCancelled  StatusClass = "cancelled"
	StatusUnknown    StatusClass = "unknown"
)

func (s StatusClass) Valid() bool {
	switch s {
	case StatusOpen, StatusInProgress, StatusDone, StatusCancelled, StatusUnknown:
		return true
	}
	return false
}

const (
	SyncSynced   = "synced"
	SyncPending  = "pending"
	SyncStale    = "stale"
	SyncConflict = "conflict"
	SyncError    = "error"

	ExternalTypeServiceOrder = "service_order"
)

type ExternalRecord struct {
	ID              uuid.UUID
	TenantID        uuid.UUID
	IntegrationID   uuid.UUID
	ExternalSystem  string
	ExternalType    string
	ExternalID      string
	DisplayRef      string
	ExternalStatus  string
	StatusClass     StatusClass
	SyncState       string
	SourceUpdatedAt *time.Time
	LastSyncedAt    *time.Time
	CreatedBy       *uuid.UUID
	Version         int
	CreatedAt       time.Time
	UpdatedAt       time.Time
}

type ExternalLink struct {
	ID               uuid.UUID
	TenantID         uuid.UUID
	ExternalRecordID uuid.UUID
	SessionID        *uuid.UUID
	CaseID           *uuid.UUID
	TaskID           *uuid.UUID
	LinkedBy         *uuid.UUID
	LinkedAt         time.Time
	UnlinkedAt       *time.Time
	UnlinkedBy       *uuid.UUID
}

// Snapshot is what the ERP says about a record right now. UpdatedAt is the PROVIDER's own update time: it orders snapshots, so a late one never rolls the projection back.
type Snapshot struct {
	ExternalType   string
	ExternalID     string
	DisplayRef     string
	ExternalStatus string
	StatusClass    StatusClass
	UpdatedAt      *time.Time
	// CorrelationKey is the key OMNIRA sent when it asked for the record, when the ERP echoes it back. A snapshot that carries a DIFFERENT key is not the answer to
	// the request at hand and is never trusted as one; empty = the ERP does not echo it.
	CorrelationKey string
}

func (s Snapshot) Clean() (Snapshot, error) {
	out := s
	if !IsToken(out.ExternalType) {
		return Snapshot{}, invalid("the ERP answered with an unusable record type")
	}
	out.ExternalID = strings.TrimSpace(out.ExternalID)
	if out.ExternalID == "" || utf8.RuneCountInString(out.ExternalID) > 120 {
		return Snapshot{}, invalid("the ERP answered with an unusable record id")
	}
	if utf8.RuneCountInString(out.DisplayRef) > 120 {
		out.DisplayRef = string([]rune(out.DisplayRef)[:120])
	}
	if utf8.RuneCountInString(out.ExternalStatus) > 80 {
		out.ExternalStatus = string([]rune(out.ExternalStatus)[:80])
	}
	if !out.StatusClass.Valid() {
		out.StatusClass = StatusUnknown
	}
	if out.UpdatedAt != nil { // the database keeps microseconds: compare what it can keep
		t := out.UpdatedAt.UTC().Truncate(time.Microsecond)
		out.UpdatedAt = &t
	}
	return out, nil
}

// LinkInput ties an ERP record to exactly one session, case or task.
type LinkInput struct {
	IntegrationID uuid.UUID
	ExternalType  string
	ExternalID    string
	SessionID     *uuid.UUID
	CaseID        *uuid.UUID
	TaskID        *uuid.UUID
}

func (in LinkInput) Normalize() (LinkInput, error) {
	out := in
	if out.IntegrationID == uuid.Nil {
		return LinkInput{}, invalid("integration_id is required")
	}
	if !IsToken(out.ExternalType) {
		return LinkInput{}, invalid("external_type must be a lower case token")
	}
	out.ExternalID = strings.TrimSpace(out.ExternalID)
	if out.ExternalID == "" || utf8.RuneCountInString(out.ExternalID) > 120 || strings.ContainsAny(out.ExternalID, "\n\r\t") {
		return LinkInput{}, invalid("external_id is required (up to 120 characters, one line)")
	}
	n := 0
	for _, p := range []*uuid.UUID{out.SessionID, out.CaseID, out.TaskID} {
		if p != nil {
			n++
		}
	}
	if n != 1 {
		return LinkInput{}, invalid("a record is linked to exactly one of session_id, case_id, task_id")
	}
	return out, nil
}

// Events of the external side.
const (
	EvExternalLinked        = "external_record.linked"
	EvExternalUnlinked      = "external_record.unlinked"
	EvExternalStatusChanged = "external_record.status_changed"
	EvExternalRequested     = "external_request.created"
	EvExternalRequestState  = "external_request.state_changed"
)
