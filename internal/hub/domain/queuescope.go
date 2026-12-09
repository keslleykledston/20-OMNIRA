package domain

import (
	"fmt"

	"github.com/google/uuid"
)

// Queue scope of a Hub contract (hub_tenant_service_contracts.service_scope, migration 000219). Three explicit modes and one transitional:
//
//	all         {"queues":"all"}                       every queue of the company (and conversations without a queue): an explicit choice
//	listed      {"queues":"listed","queue_ids":[...]}  only those queues
//	none        {"queues":"none"} or no marker          no queue at all: the default of a new contract
//	legacy_all  {"queues":"legacy_all"}                a contract that existed before 000219 without a list; same access as all, flagged for review
//
// The database is the authority (hub_scope_all_queues + the queue_ids allowlist in has_active_hub_access and its cost twins); ParseQueueScope is
// its exact mirror for the Go side.
const (
	QueueScopeAll       = "all"
	QueueScopeListed    = "listed"
	QueueScopeNone      = "none"
	QueueScopeLegacyAll = "legacy_all"
)

type QueueScope struct {
	Mode     string   `json:"mode"`
	QueueIDs []string `json:"queue_ids"`
	// NeedsReview: legacy_all, a contract whose "every queue" nobody chose explicitly yet.
	NeedsReview bool `json:"needs_review"`
}

// ParseQueueScope reads a stored service_scope the way SQL does. A nil scope (JSON null, a row not loaded), a missing or malformed queue_ids and an
// empty list all read as none: never as unrestricted.
func ParseQueueScope(scope map[string]any) QueueScope {
	if scope == nil {
		return QueueScope{Mode: QueueScopeNone, QueueIDs: []string{}}
	}
	switch scope["queues"] {
	case QueueScopeAll:
		return QueueScope{Mode: QueueScopeAll, QueueIDs: []string{}}
	case QueueScopeLegacyAll:
		return QueueScope{Mode: QueueScopeLegacyAll, QueueIDs: []string{}, NeedsReview: true}
	}
	list, ok := scope["queue_ids"].([]any) // JSON null, string, number and object all land here and deny
	ids := []string{}
	if ok {
		for _, v := range list {
			if s, ok := v.(string); ok {
				ids = append(ids, s)
			}
		}
	}
	if len(ids) == 0 {
		return QueueScope{Mode: QueueScopeNone, QueueIDs: []string{}}
	}
	return QueueScope{Mode: QueueScopeListed, QueueIDs: ids}
}

// Allows: may a resource in this queue (nil = no queue) be served under the scope?
func (s QueueScope) Allows(queue *uuid.UUID) bool {
	switch s.Mode {
	case QueueScopeAll, QueueScopeLegacyAll:
		return true
	case QueueScopeListed:
		if queue == nil {
			return false
		}
		for _, id := range s.QueueIDs {
			if id == queue.String() {
				return true
			}
		}
	}
	return false
}

// NewQueueScope validates an administrator's choice: all, none, or listed with at least one queue (deduplicated, canonical text). legacy_all is
// never a choice.
func NewQueueScope(mode string, queues []uuid.UUID) (QueueScope, error) {
	switch mode {
	case QueueScopeAll, QueueScopeNone:
		if len(queues) > 0 {
			return QueueScope{}, fmt.Errorf("queue scope %q takes no queue list", mode)
		}
		return QueueScope{Mode: mode, QueueIDs: []string{}}, nil
	case QueueScopeListed:
		seen := map[uuid.UUID]bool{}
		ids := []string{}
		for _, q := range queues {
			if q == uuid.Nil {
				return QueueScope{}, fmt.Errorf("queue ids must not be nil")
			}
			if !seen[q] {
				seen[q] = true
				ids = append(ids, q.String())
			}
		}
		if len(ids) == 0 {
			return QueueScope{}, fmt.Errorf("a listed queue scope needs at least one queue (choose none for no queue)")
		}
		return QueueScope{Mode: QueueScopeListed, QueueIDs: ids}, nil
	}
	return QueueScope{}, fmt.Errorf("queue scope must be all, listed or none")
}

// Stored is the JSON written into service_scope for the scope (merged over the other keys of the object by the writer).
func (s QueueScope) Stored() map[string]any {
	if s.Mode == QueueScopeListed {
		return map[string]any{"queues": QueueScopeListed, "queue_ids": s.QueueIDs}
	}
	return map[string]any{"queues": s.Mode}
}
