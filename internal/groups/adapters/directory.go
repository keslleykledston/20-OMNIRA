package adapters

import (
	"context"

	"github.com/google/uuid"

	channeldomain "github.com/omnira/omnira/internal/channels/domain"
)

// ConnectionFinder is the part of the channel connection repository the directory needs.
type ConnectionFinder interface {
	FindByTenant(ctx context.Context, tenantID uuid.UUID) ([]*channeldomain.ChannelConnection, error)
}

// GroupLister is the provider call that lists the groups of a connection's WhatsApp account.
type GroupLister interface {
	ListGroups(ctx context.Context, conn channeldomain.ChannelConnection) ([]channeldomain.ProviderGroup, error)
}

// WahaDirectory lists the groups of one of the tenant's active WAHA connections. A tenant may run more
// than one WhatsApp instance at once; connectionHint uuid.Nil picks the tenant's single active connection
// (ambiguous and refused, rather than guessed, when there is more than one); a non-nil hint picks exactly
// that connection, refused if it is not an active WAHA connection of THIS tenant.
type WahaDirectory struct {
	conns  ConnectionFinder
	lister GroupLister
}

func NewWahaDirectory(conns ConnectionFinder, lister GroupLister) *WahaDirectory {
	return &WahaDirectory{conns: conns, lister: lister}
}

var _ SplitDirectory = (*WahaDirectory)(nil)

// List chooses the connection and lists its groups in one piece (callers that hold a session while they wait). The HTTP handlers use Choose and
// ListChosen apart, so WhatsApp is asked with no transaction open (CP.09 R9).
func (d *WahaDirectory) List(ctx context.Context, tenantID, connectionHint uuid.UUID) (uuid.UUID, []channeldomain.ProviderGroup, error) {
	chosen, err := d.Choose(ctx, tenantID, connectionHint)
	if err != nil {
		return uuid.Nil, nil, err
	}
	groups, err := d.ListChosen(ctx, chosen)
	if err != nil {
		return uuid.Nil, nil, err
	}
	return chosen.ID, groups, nil
}

// ListChosen asks WhatsApp for the groups of a connection Choose returned. It reads no database row.
func (d *WahaDirectory) ListChosen(ctx context.Context, conn channeldomain.ChannelConnection) ([]channeldomain.ProviderGroup, error) {
	return d.lister.ListGroups(ctx, conn)
}

// Choose reads the tenant's connections (database) and picks the one to list: the hint, or the single active WAHA connection.
func (d *WahaDirectory) Choose(ctx context.Context, tenantID, connectionHint uuid.UUID) (channeldomain.ChannelConnection, error) {
	all, err := d.conns.FindByTenant(ctx, tenantID)
	if err != nil {
		return channeldomain.ChannelConnection{}, err
	}
	var active []*channeldomain.ChannelConnection
	for _, c := range all {
		if c != nil && c.TenantID == tenantID && c.Provider == channeldomain.ProviderWAHA && c.Status == channeldomain.ConnectionStatusActive {
			active = append(active, c)
		}
	}
	var chosen *channeldomain.ChannelConnection
	if connectionHint != uuid.Nil {
		for _, c := range active {
			if c.ID == connectionHint {
				chosen = c
				break
			}
		}
		if chosen == nil {
			return channeldomain.ChannelConnection{}, ErrNoConnection
		}
	} else {
		switch len(active) {
		case 0:
			return channeldomain.ChannelConnection{}, ErrNoConnection
		case 1:
			chosen = active[0]
		default:
			return channeldomain.ChannelConnection{}, ErrAmbiguousConnection
		}
	}
	return *chosen, nil
}
