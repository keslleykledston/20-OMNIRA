package ports

import (
	"context"
	"time"

	"github.com/google/uuid"
	"github.com/omnira/omnira/internal/hub/domain"
)

// HubRepository provides access to Hub data
type HubRepository interface {
	// ServiceHub operations
	GetServiceHubByID(ctx context.Context, hubID uuid.UUID) (*domain.ServiceHub, error)
	CreateServiceHub(ctx context.Context, hub *domain.ServiceHub) error

	// HubMembership operations
	GetHubMembership(ctx context.Context, hubID, userID uuid.UUID) (*domain.HubMembership, error)
	ListHubMemberships(ctx context.Context, hubID uuid.UUID) ([]*domain.HubMembership, error)
	CreateHubMembership(ctx context.Context, membership *domain.HubMembership) error

	// ServiceContract operations
	GetActiveServiceContract(ctx context.Context, hubID, tenantID uuid.UUID) (*domain.ServiceContract, error)
	GetServiceContract(ctx context.Context, contractID uuid.UUID) (*domain.ServiceContract, error)
	ListServiceContractsByHub(ctx context.Context, hubID uuid.UUID) ([]*domain.ServiceContract, error)
	ListServiceContractsByTenant(ctx context.Context, tenantID uuid.UUID) ([]*domain.ServiceContract, error)
	CreateServiceContract(ctx context.Context, contract *domain.ServiceContract) error
	UpdateServiceContractStatus(ctx context.Context, contractID uuid.UUID, status string) error

	// EffectiveAccessGrant operations
	GetEffectiveGrant(ctx context.Context, hubID, userID, tenantID uuid.UUID) (*domain.EffectiveAccessGrant, error)
	ListEffectiveGrantsForUser(ctx context.Context, hubID, userID uuid.UUID) ([]*domain.EffectiveAccessGrant, error)
	ListEffectiveGrantsForTenant(ctx context.Context, hubID, tenantID uuid.UUID) ([]*domain.EffectiveAccessGrant, error)
	CreateEffectiveGrant(ctx context.Context, grant *domain.EffectiveAccessGrant) error
	InvalidateGrantsForContract(ctx context.Context, contractID uuid.UUID) error

	// HubInboxItem operations
	GetHubInboxItem(ctx context.Context, hubID, tenantID, conversationID uuid.UUID) (*domain.HubInboxItem, error)
	GetHubInboxItemByID(ctx context.Context, hubID, itemID uuid.UUID) (*domain.HubInboxItem, error)
	ListHubInboxItems(ctx context.Context, hubID uuid.UUID, filter InboxFilter, limit int, cursor string) ([]*domain.HubInboxItem, string, error)
	CountHubInboxSegments(ctx context.Context, hubID uuid.UUID, onlyTenants []uuid.UUID, actor uuid.UUID, groupCutoff time.Time) (InboxCounts, error)
	UpsertHubInboxItem(ctx context.Context, item *domain.HubInboxItem) error
	DeleteHubInboxItem(ctx context.Context, hubID, tenantID, conversationID uuid.UUID) error

	// WorkPool operations
	GetWorkPool(ctx context.Context, poolID uuid.UUID) (*domain.WorkPool, error)
	ListWorkPoolsByHub(ctx context.Context, hubID uuid.UUID) ([]*domain.WorkPool, error)
	CreateWorkPool(ctx context.Context, pool *domain.WorkPool) error

	// Skill operations
	GetSkill(ctx context.Context, skillID uuid.UUID) (*domain.Skill, error)
	ListSkillsByHub(ctx context.Context, hubID uuid.UUID) ([]*domain.Skill, error)
	CreateSkill(ctx context.Context, skill *domain.Skill) error

	// AgentSkill operations
	GetAgentSkill(ctx context.Context, userID, skillID uuid.UUID) (*domain.AgentSkill, error)
	ListAgentSkills(ctx context.Context, userID uuid.UUID) ([]*domain.AgentSkill, error)
	CreateAgentSkill(ctx context.Context, agentSkill *domain.AgentSkill) error
}

// Inbox segments of the screen (the same idea as the tenant inbox's Todas / Aguardando / Minhas / Encerradas). They only NARROW
// what RLS already shows the caller; none of them can widen it.
const (
	SegmentAll     = ""        // no narrowing (the API before segments existed)
	SegmentOpen    = "open"    // not finalized
	SegmentWaiting = "waiting" // not finalized and nobody holds it: the queue of pending attendances
	SegmentMine    = "mine"    // not finalized and held by the caller
	SegmentClosed  = "closed"  // finalized: the history
)

// InboxFilter narrows a Hub inbox page. Tenants is the screen's company filter; Actor is the caller (needed by SegmentMine).
type InboxFilter struct {
	Tenants []uuid.UUID
	Segment string
	Query   string
	Actor   uuid.UUID
	// View (group-operations F2): "", "all", "private" or "group", the same semantics as the tenant inbox's `view` and only for the companies whose
	// inbox_group_views switch is ON (a company with it OFF is listed as before). "" = no view. GroupCutoff is the instant at or after which a group's last message
	// is recent for "all" (inclusive); the handler computes it with its clock.
	View        string
	GroupCutoff time.Time
}

// InboxCounts is how many items each segment holds for the caller (under RLS), ignoring the segment and the search of the page.
type InboxCounts struct {
	Open    int `json:"open"`
	Waiting int `json:"waiting"`
	Mine    int `json:"mine"`
	Closed  int `json:"closed"`
	// F3 (group-operations), the caller's own, in the companies whose inbox_group_views switch is ON and among their OPEN GROUP items: UNITS are DISTINCT GROUP CONVERSATIONS, never
	// messages. GroupsUnread: groups with at least one message the caller has not read (their own cursor; none yet = from the window cutoff on). GroupsWithOpenReplyObligation:
	// groups with an open reply obligation (company switch group_reply_obligations ON). Both ignore the segment and the search of the page, like the other counters.
	GroupsUnread                  int `json:"groups_unread"`
	GroupsWithOpenReplyObligation int `json:"groups_with_open_reply_obligation"`
}
