// Package domain holds the Operational Community entities (ADR-0061): a tenant-scoped, purely organizational
// grouping of wa_groups and conversations. A Community never grants access to data (RLS of wa_groups/
// conversations alone decides who can read them) and never substitutes tenant, Hub, contact, contract or
// conversation.
package domain

import (
	"errors"
	"time"

	"github.com/google/uuid"
)

// OperationalType mirrors Scenarios A-F of the "Operational Communities & Group Management" package.
type OperationalType string

const (
	TypeDirect        OperationalType = "direct"         // Cenário A: atendimento direto
	TypeOutsourcedISP OperationalType = "outsourced_isp" // Cenário B: atendimento terceirizado ISP
	TypeClientGroup   OperationalType = "client_group"   // Cenário C: grupos operacionais de um cliente
	TypeMonitoring    OperationalType = "monitoring"     // Cenário D: monitoramento de múltiplos clientes
	TypeInternal      OperationalType = "internal"       // Cenário E: comunicação interna
	TypeUnclassified  OperationalType = "unclassified"   // Cenário F: ainda sem classificação
)

func (t OperationalType) valid() bool {
	switch t {
	case TypeDirect, TypeOutsourcedISP, TypeClientGroup, TypeMonitoring, TypeInternal, TypeUnclassified:
		return true
	default:
		return false
	}
}

type CommunityStatus string

const (
	CommunityActive   CommunityStatus = "active"
	CommunityArchived CommunityStatus = "archived"
)

// Community is the organizational grouping itself. It never carries messages, contacts or SLA state —
// those stay exactly where they already live (wa_groups/conversations/tickets/conversation_sla).
type Community struct {
	ID                uuid.UUID
	TenantID          uuid.UUID
	Name              string
	Description       string
	Icon              string
	Color             string
	OperationalType   OperationalType
	PrimaryAccountID  *uuid.UUID
	ContractReference string
	SortOrder         int
	Status            CommunityStatus
	CreatedBy         *uuid.UUID
	UpdatedBy         *uuid.UUID
	CreatedAt         time.Time
	UpdatedAt         time.Time
	ArchivedAt        *time.Time
}

func NewCommunity(tenantID uuid.UUID, name string, operationalType OperationalType, createdBy uuid.UUID) (*Community, error) {
	if tenantID == uuid.Nil {
		return nil, errors.New("community: tenant is required")
	}
	if len(name) == 0 || len(name) > 200 {
		return nil, errors.New("community: name must be between 1 and 200 characters")
	}
	if operationalType == "" {
		operationalType = TypeUnclassified
	}
	if !operationalType.valid() {
		return nil, errors.New("community: invalid operational type")
	}
	return &Community{
		ID:              uuid.New(),
		TenantID:        tenantID,
		Name:            name,
		OperationalType: operationalType,
		Status:          CommunityActive,
		CreatedBy:       &createdBy,
		UpdatedBy:       &createdBy,
	}, nil
}

// LinkKind says which existing entity an item link points at — never both, see Classification.
type LinkKind string

const (
	LinkKindGroup        LinkKind = "group"
	LinkKindConversation LinkKind = "conversation"
)

type LinkClassification string

const (
	ClassificationPrimary   LinkClassification = "primary"
	ClassificationSecondary LinkClassification = "secondary"
)

type LinkOrigin string

const (
	OriginManual              LinkOrigin = "manual"
	OriginRule                LinkOrigin = "rule"
	OriginImport              LinkOrigin = "import"
	OriginAISuggestedApproved LinkOrigin = "ai_suggested_approved"
)

type LinkStatus string

const (
	LinkActive  LinkStatus = "active"
	LinkRemoved LinkStatus = "removed"
)

// ItemLink binds a Community to exactly one wa_group OR one conversation (never both — the package's rule
// that a visual grouping never duplicates or moves the underlying conversation/message data). Removing a
// link is always soft (Status=removed): it must never delete the group, its messages or its history.
type ItemLink struct {
	ID             uuid.UUID
	TenantID       uuid.UUID
	CommunityID    uuid.UUID
	GroupID        *uuid.UUID
	ConversationID *uuid.UUID
	Classification LinkClassification
	Origin         LinkOrigin
	Status         LinkStatus
	CreatedBy      *uuid.UUID
	CreatedAt      time.Time
	RemovedBy      *uuid.UUID
	RemovedAt      *time.Time
	Version        int
}

func NewGroupLink(tenantID, communityID, groupID uuid.UUID, classification LinkClassification, origin LinkOrigin, createdBy uuid.UUID) (*ItemLink, error) {
	return newItemLink(tenantID, communityID, &groupID, nil, classification, origin, createdBy)
}

func NewConversationLink(tenantID, communityID, conversationID uuid.UUID, classification LinkClassification, origin LinkOrigin, createdBy uuid.UUID) (*ItemLink, error) {
	return newItemLink(tenantID, communityID, nil, &conversationID, classification, origin, createdBy)
}

func newItemLink(tenantID, communityID uuid.UUID, groupID, conversationID *uuid.UUID, classification LinkClassification, origin LinkOrigin, createdBy uuid.UUID) (*ItemLink, error) {
	if tenantID == uuid.Nil || communityID == uuid.Nil {
		return nil, errors.New("community item link: tenant and community are required")
	}
	if (groupID == nil) == (conversationID == nil) {
		return nil, errors.New("community item link: exactly one of group or conversation is required")
	}
	if classification != ClassificationPrimary && classification != ClassificationSecondary {
		return nil, errors.New("community item link: invalid classification")
	}
	switch origin {
	case OriginManual, OriginRule, OriginImport, OriginAISuggestedApproved:
	default:
		return nil, errors.New("community item link: invalid origin")
	}
	return &ItemLink{
		ID:             uuid.New(),
		TenantID:       tenantID,
		CommunityID:    communityID,
		GroupID:        groupID,
		ConversationID: conversationID,
		Classification: classification,
		Origin:         origin,
		Status:         LinkActive,
		CreatedBy:      &createdBy,
		Version:        1,
	}, nil
}
