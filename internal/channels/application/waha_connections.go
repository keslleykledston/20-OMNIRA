package application

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/omnira/omnira/internal/channels/domain"
	"github.com/omnira/omnira/internal/channels/ports"
	tenancydomain "github.com/omnira/omnira/internal/tenancy/domain"
)

const PermissionChannelManage = "channel.manage"

// PermissionIntegrationManage — gerir conexões de ERP/CRM. Para quem é membro da empresa vale o MESMO papel de channel.manage (nada muda
// para o tenant); para a gestão delegada pelo Hub é outro escopo do contrato ("integrations", não "channels").
const PermissionIntegrationManage = "integration.manage"

var (
	ErrConnForbidden       = errors.New("channel: forbidden")
	ErrConnNotFound        = errors.New("channel: connection not found")
	ErrRiskNotAcknowledged = errors.New("channel: unofficial provider risk must be acknowledged")
	ErrPublicURLMissing    = errors.New("channel: public webhook base URL is not configured")
	ErrQRUnavailable       = errors.New("channel: no QR code available in the current session state")
	ErrInvalidLabel        = errors.New("channel: invalid label")
)

// ConnectionView is the only shape ever returned to clients: no secret
// material, no secret_ref, no webhook key.
type ConnectionView struct {
	ID                 uuid.UUID
	Provider           string
	ProviderKind       domain.ProviderKind
	Status             domain.ConnectionStatus
	SessionStatus      ports.SessionStatus
	ExternalAccountID  string
	Capabilities       []domain.Capability
	RiskAcknowledgedAt *time.Time
	CreatedAt          time.Time
	// Label is the company's own name for the connection; Notice is "" or domain.NoticeNumberMismatch (ADR-0063).
	Label  string
	Notice string
	// CheckedAt (PILOT.4C) — when the provider was actually asked for its live
	// session status. Only refresh() sets this: List/Create never call the
	// provider, so their views carry a zero value (omitted from JSON).
	CheckedAt time.Time
	// Displays are non-secret facts the operator needs for this connection (e.g. the webhook callback URL and the verify
	// token to paste into the Meta app). Never an access token or an app secret.
	Displays map[string]string
}

// WahaConnectionService manages unofficial WhatsApp (WAHA) connections for the
// TenantContext tenant. Every operation requires channel.manage; tenant and
// actor are taken only from the TenantContext.
type WahaConnectionService struct {
	conns       ports.ChannelConnectionRepository
	credentials ports.CredentialStore
	sessions    ports.SessionController
	perms       ports.PermissionChecker
	audit       ports.ChannelAudit
	publicURL   string
}

func NewWahaConnectionService(conns ports.ChannelConnectionRepository, credentials ports.CredentialStore, sessions ports.SessionController, perms ports.PermissionChecker, audit ports.ChannelAudit, publicWebhookBaseURL string) *WahaConnectionService {
	return &WahaConnectionService{conns: conns, credentials: credentials, sessions: sessions, perms: perms, audit: audit, publicURL: strings.TrimRight(publicWebhookBaseURL, "/")}
}

func (s *WahaConnectionService) authorize(ctx context.Context) (*tenancydomain.TenantContext, error) {
	tc, err := tenancydomain.FromContext(ctx)
	if err != nil || !tc.MayManageAsTenant() {
		return nil, ErrConnForbidden
	}
	ok, err := s.perms.HasPermission(ctx, tc.ActorID, PermissionChannelManage)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, ErrConnForbidden
	}
	return tc, nil
}

// load returns the tenant's WAHA connection or ErrConnNotFound. RLS hides
// other tenants' rows; the explicit tenant check is defense in depth.
func (s *WahaConnectionService) load(ctx context.Context, tc *tenancydomain.TenantContext, id uuid.UUID) (*domain.ChannelConnection, error) {
	conn, err := s.conns.FindByID(ctx, id)
	if err != nil {
		return nil, err
	}
	// A removed connection (revoked) is final: it keeps the history that points at it, but it is no longer something to read,
	// start, stop or pair. Without this, refresh() would bring it back to "pending" from the provider's "missing" session.
	if conn == nil || conn.TenantID != tc.TenantID || conn.Provider != domain.ProviderWAHA || conn.Status == domain.ConnectionStatusRevoked {
		return nil, ErrConnNotFound
	}
	return conn, nil
}

func view(c *domain.ChannelConnection, session ports.SessionStatus) ConnectionView {
	return ConnectionView{ID: c.ID, Provider: c.Provider, ProviderKind: c.ProviderKind, Status: c.Status, SessionStatus: session,
		ExternalAccountID: c.ExternalAccountID, Capabilities: c.Capabilities, RiskAcknowledgedAt: c.RiskAcknowledgedAt, CreatedAt: c.CreatedAt,
		Label: c.Label, Notice: c.Notice}
}

// Create registers a pending WAHA connection. The unofficial-provider risk
// acknowledgement is mandatory and recorded with the acknowledging actor.
func (s *WahaConnectionService) Create(ctx context.Context, riskAcknowledged bool) (ConnectionView, error) {
	tc, err := s.authorize(ctx)
	if err != nil {
		return ConnectionView{}, err
	}
	if !riskAcknowledged {
		return ConnectionView{}, ErrRiskNotAcknowledged
	}
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		return ConnectionView{}, fmt.Errorf("channel: generate webhook key: %w", err)
	}
	now := time.Now().UTC()
	id := uuid.New()
	conn := &domain.ChannelConnection{
		ID: id, TenantID: tc.TenantID, Channel: domain.ChannelWhatsApp, Provider: domain.ProviderWAHA,
		ProviderKind: domain.ProviderKindUnofficial, ExternalNumberID: id.String(), ProviderSessionRef: "omnira_" + id.String(),
		Status:             domain.ConnectionStatusPending,
		Capabilities:       []domain.Capability{domain.CapabilityText, domain.CapabilityDeliveryStatus, domain.CapabilitySessionPairing, domain.CapabilityQRPairing},
		RiskAcknowledgedAt: &now, RiskAcknowledgedBy: &tc.ActorID, CreatedAt: now, UpdatedAt: now,
	}
	if err := s.conns.Store(ctx, conn); err != nil {
		return ConnectionView{}, err
	}
	ref, err := s.credentials.Store(ctx, conn.ID, ports.Credential{Fields: map[string]string{"webhook_hmac_key": hex.EncodeToString(key)}})
	if err != nil {
		return ConnectionView{}, err
	}
	conn.SecretRef = ref
	if err := s.conns.Update(ctx, conn); err != nil {
		return ConnectionView{}, err
	}
	if err := s.audit.Record(ctx, "channel.connection_created", "channel_connection", conn.ID, map[string]any{"provider": conn.Provider, "risk_acknowledged": true}); err != nil {
		return ConnectionView{}, err
	}
	return view(conn, ports.SessionMissing), nil
}

func (s *WahaConnectionService) CreateConnection(ctx context.Context, req ConnectionCreateRequest) (ConnectionView, error) {
	if req.Provider != "" && req.Provider != domain.ProviderWAHA {
		return ConnectionView{}, ErrProviderNotFound
	}
	return s.Create(ctx, req.RiskAcknowledged)
}

func (s *WahaConnectionService) List(ctx context.Context) ([]ConnectionView, error) {
	tc, err := s.authorize(ctx)
	if err != nil {
		return nil, err
	}
	all, err := s.conns.FindByTenant(ctx, tc.TenantID)
	if err != nil {
		return nil, err
	}
	out := []ConnectionView{}
	for _, c := range all {
		if c.Provider == domain.ProviderWAHA && c.TenantID == tc.TenantID && c.Status != domain.ConnectionStatusRevoked {
			out = append(out, view(c, ""))
		}
	}
	return out, nil
}

// Get refreshes the live session state and persists the resulting status.
func (s *WahaConnectionService) Get(ctx context.Context, id uuid.UUID) (ConnectionView, error) {
	tc, err := s.authorize(ctx)
	if err != nil {
		return ConnectionView{}, err
	}
	conn, err := s.load(ctx, tc, id)
	if err != nil {
		return ConnectionView{}, err
	}
	return s.refresh(ctx, conn)
}

func (s *WahaConnectionService) refresh(ctx context.Context, conn *domain.ChannelConnection) (ConnectionView, error) {
	checkedAt := time.Now().UTC()
	status, err := s.sessions.Status(ctx, *conn)
	if err != nil {
		return ConnectionView{}, err
	}
	next := conn.Status
	switch status {
	case ports.SessionWorking:
		if conn.RequiresRiskAcknowledgement() {
			next = domain.ConnectionStatusPending
		} else {
			next = domain.ConnectionStatusActive
		}
	case ports.SessionStarting, ports.SessionNeedsQR, ports.SessionMissing:
		next = domain.ConnectionStatusPending
	case ports.SessionStopped:
		next = domain.ConnectionStatusDisconnected
	case ports.SessionFailed:
		next = domain.ConnectionStatusFailed
	}
	changed := next != conn.Status
	if status == ports.SessionWorking {
		// The number a connection is first paired with is its identity (ADR-0063): conversations and groups hang from it. The provider
		// is asked who is paired; when it cannot say (error, or an id that is not a phone) nothing is concluded.
		acct, err := s.sessions.Account(ctx, *conn)
		switch {
		case err != nil || acct == "":
		case conn.ExternalAccountID == "":
			conn.ExternalAccountID, changed = acct, true
		case !sameNumber(acct, conn.ExternalAccountID):
			return s.stopForNumberMismatch(ctx, conn, checkedAt)
		case conn.Notice != "":
			conn.Notice, changed = "", true // the right number is back
		}
	}
	if changed {
		conn.Status = next
		if err := s.conns.Update(ctx, conn); err != nil {
			return ConnectionView{}, err
		}
	}
	v := view(conn, status)
	v.CheckedAt = checkedAt
	return v, nil
}

// stopForNumberMismatch: another number was paired on this connection. The session is stopped (not deleted: if the provider merely
// reported the same account differently, starting it again needs no new pairing) and the reason is kept on the row, so the screen can
// say why the channel is down for as long as it is.
func (s *WahaConnectionService) stopForNumberMismatch(ctx context.Context, conn *domain.ChannelConnection, checkedAt time.Time) (ConnectionView, error) {
	if err := s.sessions.Stop(ctx, *conn); err != nil {
		return ConnectionView{}, err
	}
	conn.Status, conn.Notice = domain.ConnectionStatusDisconnected, domain.NoticeNumberMismatch
	if err := s.conns.Update(ctx, conn); err != nil {
		return ConnectionView{}, err
	}
	// no number in the audit trail: the fact is enough, and a phone number is personal data
	if err := s.audit.Record(ctx, "channel.number_mismatch", "channel_connection", conn.ID, map[string]any{"provider": conn.Provider}); err != nil {
		return ConnectionView{}, err
	}
	v := view(conn, ports.SessionStopped)
	v.CheckedAt = checkedAt
	return v, nil
}

// sameNumber compares two account identifiers by their digits only.
func sameNumber(a, b string) bool {
	digits := func(s string) string {
		var out strings.Builder
		for _, r := range s {
			if r >= '0' && r <= '9' {
				out.WriteRune(r)
			}
		}
		return out.String()
	}
	return digits(a) == digits(b)
}

// Rename sets the company's own name for the connection (ADR-0063). Empty clears it. The label is plain text for people: trimmed,
// inner whitespace collapsed, no control characters, at most domain.MaxLabelLength characters.
func (s *WahaConnectionService) Rename(ctx context.Context, id uuid.UUID, label string) (ConnectionView, error) {
	tc, err := s.authorize(ctx)
	if err != nil {
		return ConnectionView{}, err
	}
	conn, err := s.load(ctx, tc, id)
	if err != nil {
		return ConnectionView{}, err
	}
	clean, err := CleanLabel(label)
	if err != nil {
		return ConnectionView{}, err
	}
	if clean == conn.Label {
		return view(conn, ""), nil
	}
	conn.Label = clean
	if err := s.conns.Update(ctx, conn); err != nil {
		return ConnectionView{}, err
	}
	if err := s.audit.Record(ctx, "channel.connection_renamed", "channel_connection", conn.ID, map[string]any{"provider": conn.Provider}); err != nil {
		return ConnectionView{}, err
	}
	return view(conn, ""), nil
}

// CleanLabel normalizes a label or refuses it (ErrInvalidLabel).
func CleanLabel(label string) (string, error) {
	for _, r := range label {
		if unicode.IsControl(r) && r != '\t' && r != '\n' && r != '\r' {
			return "", ErrInvalidLabel
		}
	}
	clean := strings.Join(strings.Fields(label), " ")
	if utf8.RuneCountInString(clean) > domain.MaxLabelLength {
		return "", ErrInvalidLabel
	}
	return clean, nil
}

// StartSession is idempotent: it creates the provider session (with this
// connection's webhook) only when missing, and starts it unless already up.
func (s *WahaConnectionService) StartSession(ctx context.Context, id uuid.UUID) (ConnectionView, error) {
	tc, err := s.authorize(ctx)
	if err != nil {
		return ConnectionView{}, err
	}
	conn, err := s.load(ctx, tc, id)
	if err != nil {
		return ConnectionView{}, err
	}
	if conn.RequiresRiskAcknowledgement() {
		return ConnectionView{}, ErrRiskNotAcknowledged
	}
	status, err := s.sessions.Status(ctx, *conn)
	if err != nil {
		return ConnectionView{}, err
	}
	if conn.Notice == domain.NoticeNumberMismatch && status != ports.SessionMissing {
		// The stored session belongs to the WRONG number: starting it would only be stopped again. The operator asked to connect
		// again, so that session is discarded and a new pairing (QR) begins.
		if err := s.sessions.Delete(ctx, *conn); err != nil {
			return ConnectionView{}, err
		}
		status = ports.SessionMissing
	}
	if status == ports.SessionMissing {
		if s.publicURL == "" {
			return ConnectionView{}, ErrPublicURLMissing
		}
		if err := s.sessions.Create(ctx, *conn, s.publicURL); err != nil {
			return ConnectionView{}, err
		}
	}
	if status != ports.SessionWorking && status != ports.SessionStarting && status != ports.SessionNeedsQR {
		if err := s.sessions.Start(ctx, *conn); err != nil {
			return ConnectionView{}, err
		}
	}
	if err := s.audit.Record(ctx, "channel.session_started", "channel_connection", conn.ID, map[string]any{"previous_session_status": string(status)}); err != nil {
		return ConnectionView{}, err
	}
	return s.refresh(ctx, conn)
}

func (s *WahaConnectionService) StopSession(ctx context.Context, id uuid.UUID) (ConnectionView, error) {
	tc, err := s.authorize(ctx)
	if err != nil {
		return ConnectionView{}, err
	}
	conn, err := s.load(ctx, tc, id)
	if err != nil {
		return ConnectionView{}, err
	}
	status, err := s.sessions.Status(ctx, *conn)
	if err != nil {
		return ConnectionView{}, err
	}
	if status != ports.SessionMissing && status != ports.SessionStopped {
		if err := s.sessions.Stop(ctx, *conn); err != nil {
			return ConnectionView{}, err
		}
	}
	if err := s.audit.Record(ctx, "channel.session_stopped", "channel_connection", conn.ID, map[string]any{"previous_session_status": string(status)}); err != nil {
		return ConnectionView{}, err
	}
	return s.refresh(ctx, conn)
}

// Remove takes the connection out of use for good (ADR-0063): the provider session is deleted (the device is unlinked) and the
// row becomes "revoked". The row itself stays because conversations, messages and groups point at it; a revoked connection is
// not listed, cannot be started again and is refused by the delivery path. Removing twice is not an error.
func (s *WahaConnectionService) Remove(ctx context.Context, id uuid.UUID) error {
	tc, err := s.authorize(ctx)
	if err != nil {
		return err
	}
	conn, err := s.conns.FindByID(ctx, id)
	if err != nil {
		return err
	}
	if conn == nil || conn.TenantID != tc.TenantID || conn.Provider != domain.ProviderWAHA {
		return ErrConnNotFound
	}
	if conn.Status == domain.ConnectionStatusRevoked {
		return nil
	}
	// provider first: if it cannot be reached nothing changes here, and the operator can try again
	if err := s.sessions.Delete(ctx, *conn); err != nil {
		return err
	}
	previous := conn.Status
	conn.Status = domain.ConnectionStatusRevoked
	if err := s.conns.Update(ctx, conn); err != nil {
		return err
	}
	return s.audit.Record(ctx, "channel.connection_removed", "channel_connection", conn.ID, map[string]any{"provider": conn.Provider, "previous_status": string(previous)})
}

// QR returns the pairing code only while the session is waiting for a scan.
func (s *WahaConnectionService) QR(ctx context.Context, id uuid.UUID) (ports.QRImage, error) {
	tc, err := s.authorize(ctx)
	if err != nil {
		return ports.QRImage{}, err
	}
	conn, err := s.load(ctx, tc, id)
	if err != nil {
		return ports.QRImage{}, err
	}
	status, err := s.sessions.Status(ctx, *conn)
	if err != nil {
		return ports.QRImage{}, err
	}
	if status != ports.SessionNeedsQR {
		return ports.QRImage{}, ErrQRUnavailable
	}
	return s.sessions.QR(ctx, *conn)
}
