package domain

// Group subjects (group-operations F5, ADR-0062 "Demandas no grupo"). The subject of a group IS the occurrence (service_case, decision D3): this file only holds what the
// subject adds around it, the evidence that ties messages to it and the per-demand SLA indicator. States, responsible, reopening and their history stay in servicectx.

import (
	"errors"
	"time"

	"github.com/google/uuid"
)

// Relation says what a message is for a subject.
type Relation string

const (
	RelationOrigin   Relation = "origin"   // the message that started the demand (at most one per subject; the SLA counts from it)
	RelationEvidence Relation = "evidence" // a message that sustains / adds to it
	RelationReply    Relation = "reply"    // an answer given about it
)

func (r Relation) Valid() bool {
	return r == RelationOrigin || r == RelationEvidence || r == RelationReply
}

// ErrSubjectsDisabled: the company's group_case_subjects switch is OFF (403, like the reply obligations).
var ErrSubjectsDisabled = errors.New("group subjects are not enabled for this company")

// ErrCaseOpenerUnavailable: the service module is not wired in this instance (OMNIRA_SERVICE_CONTEXT_ENABLED off): a new subject cannot be opened (503).
var ErrCaseOpenerUnavailable = errors.New("opening a subject needs the service context, which is not enabled")

// Evidence is a message tied to a subject. It carries references only, never the text of the message.
type Evidence struct {
	CaseID           uuid.UUID  `json:"service_case_id"`
	MessageID        uuid.UUID  `json:"message_id"`
	Relation         Relation   `json:"relation"`
	CreatedByUserID  *uuid.UUID `json:"created_by_user_id,omitempty"`
	CreatedAt        time.Time  `json:"created_at"`
	MessageCreatedAt time.Time  `json:"message_created_at"`
	Direction        string     `json:"direction"`
}

// SLAState is the indicator of a demand: ok | at_risk | breached | none. `none` means there is NO target to measure (no policy, no queue, no calendar to count on): never a made-up one.
type SLAState string

const (
	SLAOK       SLAState = "ok"
	SLAAtRisk   SLAState = "at_risk"
	SLABreached SLAState = "breached"
	SLANone     SLAState = "none"
)

// SLA is the computed target of one demand. Everything but State is empty when State is none.
type SLA struct {
	State SLAState `json:"state"`
	// Reason says why there is no target (no_policy | no_queue | cancelled | calendar_unavailable); empty when there is one.
	Reason        string     `json:"reason,omitempty"`
	DueAt         *time.Time `json:"sla_due_at,omitempty"`
	RiskAt        *time.Time `json:"sla_risk_at,omitempty"`
	OriginAt      *time.Time `json:"sla_origin_at,omitempty"`
	OriginSource  string     `json:"sla_origin_source,omitempty"` // message (the origin evidence) | opened_at (the occurrence had none)
	BudgetSeconds int        `json:"sla_budget_seconds,omitempty"`
	Counting      string     `json:"sla_counting,omitempty"` // wall | business
	QueueID       *uuid.UUID `json:"sla_queue_id,omitempty"`
}

// Policy is the demand target that applies to a queue (queue, else sector, else tenant).
type Policy struct {
	Seconds     int
	RiskPercent int
	Counting    string
}

// Evaluate classifies a demand against its due and risk instants at `now`. A cancelled demand has no target. A resolved or closed one is judged by WHEN it was resolved (a late
// resolution stays breached, an early one stays ok); a working one by the clock. Strict: exactly at the instant it is still in time.
func Evaluate(status string, resolvedAt *time.Time, now, due, risk time.Time) SLAState {
	switch status {
	case "cancelled":
		return SLANone
	case "resolved", "closed":
		at := now
		if resolvedAt != nil {
			at = *resolvedAt
		}
		if at.After(due) {
			return SLABreached
		}
		return SLAOK
	}
	switch {
	case now.After(due):
		return SLABreached
	case !now.Before(risk):
		return SLAAtRisk
	}
	return SLAOK
}

// Subject is the list / detail row of a group's subject: the occurrence's own facts plus the evidence count, the open obligations tied to it and the SLA.
type Subject struct {
	ID              uuid.UUID  `json:"id"`
	CaseNumber      string     `json:"case_number"`
	Title           string     `json:"title"`
	Status          string     `json:"status"`
	Priority        string     `json:"priority"`
	Classification  *string    `json:"classification"`
	AssignedAgentID *uuid.UUID `json:"assigned_agent_id"`
	AssignedTeamID  *uuid.UUID `json:"assigned_team_id"`
	OpenedAt        time.Time  `json:"opened_at"`
	ResolvedAt      *time.Time `json:"resolved_at"`
	ReopenCount     int        `json:"reopen_count"`
	Version         int        `json:"version"`
	EvidenceCount   int        `json:"evidence_count"`
	OpenObligations int        `json:"open_reply_obligations"`
	SLA             SLA        `json:"sla"`
	OriginMessageAt *time.Time `json:"-"` // internal: created_at of the origin evidence
	ConversationQ   *uuid.UUID `json:"-"` // internal: queue of the conversation
}
