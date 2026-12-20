package application

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/omnira/omnira/internal/channels/domain"
	"github.com/omnira/omnira/internal/channels/ports"
	"github.com/omnira/omnira/internal/entitlements"
	tenancydomain "github.com/omnira/omnira/internal/tenancy/domain"
)

var (
	ErrProviderNotFound      = errors.New("channel: provider not found")
	ErrProviderUnavailable   = errors.New("channel: provider unavailable")
	ErrInvalidProviderInputs = errors.New("channel: invalid provider inputs")
)

type ConnectionCreateRequest struct {
	Provider         string
	Inputs           map[string]string
	RiskAcknowledged bool
}

// ConnectionManager is the provider-specific lifecycle seam used by the
// generic API. Session operations stay optional because credential and OAuth
// providers do not necessarily expose QR/start/stop semantics.
type ConnectionManager interface {
	CreateConnection(context.Context, ConnectionCreateRequest) (ConnectionView, error)
	List(context.Context) ([]ConnectionView, error)
	Get(context.Context, uuid.UUID) (ConnectionView, error)
}

type SessionConnectionManager interface {
	ConnectionManager
	StartSession(context.Context, uuid.UUID) (ConnectionView, error)
	StopSession(context.Context, uuid.UUID) (ConnectionView, error)
	QR(context.Context, uuid.UUID) (ports.QRImage, error)
}

// RemovableConnectionManager is implemented by providers whose connection can be taken out of use by the company (ADR-0063).
type RemovableConnectionManager interface {
	ConnectionManager
	Remove(context.Context, uuid.UUID) error
}

// LabelableConnectionManager is implemented by providers whose connection the company may name (ADR-0063).
type LabelableConnectionManager interface {
	ConnectionManager
	Rename(context.Context, uuid.UUID, string) (ConnectionView, error)
}

// ConnectionManagementService provides the provider-neutral management API.
// Concrete managers are registered at bootstrap; adding one does not change
// handlers or route shapes.
type ConnectionManagementService struct {
	registry ProviderRegistry
	perms    ports.PermissionChecker
	managers map[string]ConnectionManager
	gate     EntitlementGate
}

// EntitlementGate says whether the company may use a capability (ADR-0038). nil = no per-company switches.
type EntitlementGate func(ctx context.Context, tenant uuid.UUID, capability string) error

// WithEntitlements makes creating a connection depend on the company's switches (whatsapp_channel / erp_crm).
func (s *ConnectionManagementService) WithEntitlements(g EntitlementGate) *ConnectionManagementService {
	s.gate = g
	return s
}

func NewConnectionManagementService(registry ProviderRegistry, perms ports.PermissionChecker) *ConnectionManagementService {
	return &ConnectionManagementService{registry: registry, perms: perms, managers: make(map[string]ConnectionManager)}
}

func (s *ConnectionManagementService) Register(provider string, manager ConnectionManager) {
	if manager != nil {
		s.managers[provider] = manager
	}
}

func (s *ConnectionManagementService) authorize(ctx context.Context) error {
	tc, err := tenancydomain.FromContext(ctx)
	if err != nil || !tc.MayManageAsTenant() {
		return ErrConnForbidden
	}
	// Either management permission opens the catalog and the list; each provider's own manager then asks for ITS permission
	// (channel.manage for WhatsApp lines, integration.manage for ERP/CRM). A member holds both through one role permission;
	// a Hub manager holds the ones the contract delegates (scopes channels / integrations).
	for _, permission := range []string{PermissionChannelManage, PermissionIntegrationManage} {
		ok, err := s.perms.HasPermission(ctx, tc.ActorID, permission)
		if err != nil {
			return err
		}
		if ok {
			return nil
		}
	}
	return ErrConnForbidden
}

func (s *ConnectionManagementService) Providers(ctx context.Context) ([]ports.ProviderDescriptor, error) {
	if err := s.authorize(ctx); err != nil {
		return nil, err
	}
	return s.registry.Descriptors(), nil
}

func (s *ConnectionManagementService) Create(ctx context.Context, req ConnectionCreateRequest) (ConnectionView, error) {
	if err := s.authorize(ctx); err != nil {
		return ConnectionView{}, err
	}
	req.Provider = strings.TrimSpace(req.Provider)
	descriptor, err := s.registry.Descriptor(req.Provider)
	if err != nil {
		return ConnectionView{}, ErrProviderNotFound
	}
	if !descriptor.Enabled {
		return ConnectionView{}, fmt.Errorf("%w: %s", ErrProviderUnavailable, descriptor.UnavailableReason)
	}
	if err := s.entitled(ctx, descriptor.Channel); err != nil {
		return ConnectionView{}, err
	}
	if err := validateProviderInputs(descriptor, req.Inputs); err != nil {
		return ConnectionView{}, err
	}
	manager, ok := s.managers[req.Provider]
	if !ok {
		return ConnectionView{}, ErrProviderUnavailable
	}
	return manager.CreateConnection(ctx, req)
}

// entitled refuses a NEW connection when the company's operator has switched its channel family off.
func (s *ConnectionManagementService) entitled(ctx context.Context, channel domain.Channel) error {
	if s.gate == nil {
		return nil
	}
	capability := entitlements.WhatsAppChannel
	if channel == domain.ChannelERP {
		capability = entitlements.ERPCRM
	}
	tc, err := tenancydomain.FromContext(ctx)
	if err != nil || tc.TenantID == uuid.Nil {
		return ErrConnForbidden
	}
	return s.gate(ctx, tc.TenantID, capability)
}

func validateProviderInputs(descriptor ports.ProviderDescriptor, values map[string]string) error {
	allowed := make(map[string]ports.ProviderInputDescriptor, len(descriptor.Inputs))
	for _, input := range descriptor.Inputs {
		allowed[input.Key] = input
		if input.Required && strings.TrimSpace(values[input.Key]) == "" {
			return fmt.Errorf("%w: missing %s", ErrInvalidProviderInputs, input.Key)
		}
	}
	for key := range values {
		if _, ok := allowed[key]; !ok {
			return fmt.Errorf("%w: unexpected %s", ErrInvalidProviderInputs, key)
		}
	}
	return nil
}

func (s *ConnectionManagementService) List(ctx context.Context) ([]ConnectionView, error) {
	if err := s.authorize(ctx); err != nil {
		return nil, err
	}
	providers := make([]string, 0, len(s.managers))
	for provider := range s.managers {
		providers = append(providers, provider)
	}
	sort.Strings(providers)
	items := []ConnectionView{}
	for _, provider := range providers {
		found, err := s.managers[provider].List(ctx)
		if errors.Is(err, ErrConnForbidden) {
			continue // delegated scopes differ per provider: what this person may not manage is simply not listed
		}
		if err != nil {
			return nil, err
		}
		items = append(items, found...)
	}
	return items, nil
}

func (s *ConnectionManagementService) Get(ctx context.Context, id uuid.UUID) (ConnectionView, error) {
	if err := s.authorize(ctx); err != nil {
		return ConnectionView{}, err
	}
	for _, manager := range s.managers {
		item, err := manager.Get(ctx, id)
		if errors.Is(err, ErrConnNotFound) || errors.Is(err, ErrConnForbidden) {
			continue
		}
		return item, err
	}
	return ConnectionView{}, ErrConnNotFound
}

func (s *ConnectionManagementService) session(ctx context.Context, id uuid.UUID) (SessionConnectionManager, error) {
	if err := s.authorize(ctx); err != nil {
		return nil, err
	}
	for _, manager := range s.managers {
		if _, err := manager.Get(ctx, id); errors.Is(err, ErrConnNotFound) || errors.Is(err, ErrConnForbidden) {
			continue
		} else if err != nil {
			return nil, err
		}
		sessions, ok := manager.(SessionConnectionManager)
		if !ok {
			return nil, ports.ErrCapabilityNotSupported
		}
		return sessions, nil
	}
	return nil, ErrConnNotFound
}

// SessionRunner runs fn inside a SHORT database session of the caller (same tenant context, Hub grant re-authorized when there is one) and gives the connection
// back when fn returns. The probe of "Testar" (an HTTP call to the CRM/ERP or to Meta, up to its timeout) must not hold a transaction open (CP.09 R9): the
// credential is read in one short session, the probe runs with none, and the result is recorded in a new one. A nil runner means "inside the request's own
// transaction", as before.
type SessionRunner func(ctx context.Context, fn func(ctx context.Context) error) error

func within(ctx context.Context, run SessionRunner, fn func(ctx context.Context) error) error {
	if run == nil {
		return fn(ctx)
	}
	return run(ctx, fn)
}

// ErrConnChanged: the connection was changed while the probe was running (another test, a status change): the probe's verdict was about the previous state, so
// it is not written over the new one. Nothing was recorded; test again.
var ErrConnChanged = errors.New("channel: the connection changed while it was being tested")

// ConnectionStatusUpdater is the repository's conditional write for the result of a test: ONLY the status (and updated_at) of the row, and only when the row is
// still the one that was read (updated_at unchanged). false = the row moved on.
type ConnectionStatusUpdater interface {
	UpdateStatusIfUnchanged(ctx context.Context, id uuid.UUID, status domain.ConnectionStatus, expectedUpdatedAt time.Time) (bool, error)
}

// ShortTestableConnectionManager is a TestableConnectionManager whose test touches the database only in short sessions.
type ShortTestableConnectionManager interface {
	TestableConnectionManager
	TestConnectionShort(ctx context.Context, run SessionRunner, id uuid.UUID) (ConnectionView, error)
}

// recordTestOutcome writes the verdict of a test: a conditional, status-only write when the repository offers one (a short-session test), the full Update
// otherwise.
func recordTestOutcome(ctx context.Context, conns ports.ChannelConnectionRepository, conn *domain.ChannelConnection, loadedAt time.Time, short bool) error {
	if short {
		if u, ok := conns.(ConnectionStatusUpdater); ok {
			done, err := u.UpdateStatusIfUnchanged(ctx, conn.ID, conn.Status, loadedAt)
			if err != nil {
				return err
			}
			if !done {
				return ErrConnChanged
			}
			return nil
		}
	}
	return conns.Update(ctx, conn)
}

// TestableConnectionManager é implementado por provedores cuja conexão pode ser
// verificada sem sessão — o caso de credencial de CRM/ERP.
type TestableConnectionManager interface {
	ConnectionManager
	TestConnection(context.Context, uuid.UUID) (ConnectionView, error)
}

// TestConnection encontra o manager dono da conexão e pede a verificação.
// Provedor que não sabe se testar responde ErrUnsupported em vez de fingir
// sucesso.
func (s *ConnectionManagementService) TestConnection(ctx context.Context, id uuid.UUID) (ConnectionView, error) {
	if err := s.authorize(ctx); err != nil {
		return ConnectionView{}, err
	}
	for _, manager := range s.managers {
		testable, ok := manager.(TestableConnectionManager)
		if !ok {
			continue
		}
		if _, err := testable.Get(ctx, id); err != nil {
			continue
		}
		return testable.TestConnection(ctx, id)
	}
	return ConnectionView{}, ErrConnNotFound
}

// TestConnectionShort is TestConnection for a handler that released the request's transaction: the lookup of the owner runs in one short session and a manager
// that can test in short sessions (ERP/CRM, Meta) does, so no connection is held while the provider is probed. Any other manager is tested inside one short session.
func (s *ConnectionManagementService) TestConnectionShort(ctx context.Context, run SessionRunner, id uuid.UUID) (ConnectionView, error) {
	var owner TestableConnectionManager
	if err := within(ctx, run, func(c context.Context) error {
		if err := s.authorize(c); err != nil {
			return err
		}
		for _, manager := range s.managers {
			testable, ok := manager.(TestableConnectionManager)
			if !ok {
				continue
			}
			if _, err := testable.Get(c, id); err != nil {
				continue
			}
			owner = testable
			return nil
		}
		return ErrConnNotFound
	}); err != nil {
		return ConnectionView{}, err
	}
	if short, ok := owner.(ShortTestableConnectionManager); ok {
		return short.TestConnectionShort(ctx, run, id)
	}
	var out ConnectionView
	err := within(ctx, run, func(c context.Context) (err error) {
		out, err = owner.TestConnection(c, id)
		return err
	})
	return out, err
}

func (s *ConnectionManagementService) StartSession(ctx context.Context, id uuid.UUID) (ConnectionView, error) {
	manager, err := s.session(ctx, id)
	if err != nil {
		return ConnectionView{}, err
	}
	return manager.StartSession(ctx, id)
}

func (s *ConnectionManagementService) StopSession(ctx context.Context, id uuid.UUID) (ConnectionView, error) {
	manager, err := s.session(ctx, id)
	if err != nil {
		return ConnectionView{}, err
	}
	return manager.StopSession(ctx, id)
}

// Remove finds the manager that owns the connection and asks it to take the connection out of use. A provider that has no removal
// answers ErrCapabilityNotSupported instead of pretending. Each manager asks for ITS permission and its own tenant check.
func (s *ConnectionManagementService) Remove(ctx context.Context, id uuid.UUID) error {
	if err := s.authorize(ctx); err != nil {
		return err
	}
	unsupported := false
	for _, manager := range s.managers {
		removable, ok := manager.(RemovableConnectionManager)
		if !ok {
			if _, err := manager.Get(ctx, id); err == nil {
				unsupported = true
			}
			continue
		}
		err := removable.Remove(ctx, id)
		if errors.Is(err, ErrConnNotFound) || errors.Is(err, ErrConnForbidden) {
			continue
		}
		return err
	}
	if unsupported {
		return ports.ErrCapabilityNotSupported
	}
	return ErrConnNotFound
}

// Rename finds the manager that owns the connection and sets its label; a provider without labels answers ErrCapabilityNotSupported.
func (s *ConnectionManagementService) Rename(ctx context.Context, id uuid.UUID, label string) (ConnectionView, error) {
	if err := s.authorize(ctx); err != nil {
		return ConnectionView{}, err
	}
	unsupported := false
	for _, manager := range s.managers {
		labelable, ok := manager.(LabelableConnectionManager)
		if !ok {
			if _, err := manager.Get(ctx, id); err == nil {
				unsupported = true
			}
			continue
		}
		v, err := labelable.Rename(ctx, id, label)
		if errors.Is(err, ErrConnNotFound) || errors.Is(err, ErrConnForbidden) {
			continue
		}
		return v, err
	}
	if unsupported {
		return ConnectionView{}, ports.ErrCapabilityNotSupported
	}
	return ConnectionView{}, ErrConnNotFound
}

func (s *ConnectionManagementService) QR(ctx context.Context, id uuid.UUID) (ports.QRImage, error) {
	manager, err := s.session(ctx, id)
	if err != nil {
		return ports.QRImage{}, err
	}
	return manager.QR(ctx, id)
}
