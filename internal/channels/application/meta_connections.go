package application

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/omnira/omnira/internal/channels/domain"
	"github.com/omnira/omnira/internal/channels/ports"
	tenancydomain "github.com/omnira/omnira/internal/tenancy/domain"
)

// MetaAccountInfo is what the read-only probe learns about a WhatsApp Cloud number.
type MetaAccountInfo struct {
	DisplayPhoneNumber string
	VerifiedName       string
	QualityRating      string
	Status             string
	NameStatus         string
	// WebhookSubscribed is nil when it could not be read (never a reason to fail the credential check).
	WebhookSubscribed *bool
}

// MetaAccountProbe checks a token against the Graph API. It must be read-only: "Testar conexão" is a button.
type MetaAccountProbe interface {
	Probe(ctx context.Context, token, phoneNumberID, wabaID string) (MetaAccountInfo, error)
}

// ErrMetaNumberTaken: that phone number id is already connected (to this or another tenant: the answer is the same, so
// it is not an oracle).
var ErrMetaNumberTaken = errors.New("channel: that WhatsApp number is already connected")

var metaDigits = regexp.MustCompile(`^[0-9]{5,20}$`)

// MetaConnectionService manages official WhatsApp (Cloud API) numbers for the TenantContext tenant. Credentials live
// only encrypted; the verify token is generated here (the connection id is part of it so the unauthenticated webhook
// handshake can find the connection without a global secret). Every operation needs channel.manage.
type MetaConnectionService struct {
	descriptor  ports.ProviderDescriptor
	conns       ports.ChannelConnectionRepository
	credentials ports.CredentialStore
	perms       ports.PermissionChecker
	audit       ports.ChannelAudit
	probe       MetaAccountProbe
	callbackURL string
}

var _ TestableConnectionManager = (*MetaConnectionService)(nil)

func NewMetaConnectionService(descriptor ports.ProviderDescriptor, conns ports.ChannelConnectionRepository, credentials ports.CredentialStore,
	perms ports.PermissionChecker, audit ports.ChannelAudit, probe MetaAccountProbe, publicBaseURL string) *MetaConnectionService {
	return &MetaConnectionService{descriptor: descriptor, conns: conns, credentials: credentials, perms: perms, audit: audit, probe: probe,
		callbackURL: strings.TrimRight(publicBaseURL, "/") + "/webhooks/v1/whatsapp/meta"}
}

func (s *MetaConnectionService) authorize(ctx context.Context) (*tenancydomain.TenantContext, error) {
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

// view adds what the operator must paste into the Meta app (callback URL and verify token) and what the last test
// learned. The access token and the app secret are never part of any view.
func (s *MetaConnectionService) view(ctx context.Context, c *domain.ChannelConnection) ConnectionView {
	v := view(c, "")
	v.Displays = map[string]string{"callback_url": s.callbackURL}
	if c.SecretRef != "" {
		if cred, err := s.credentials.Resolve(ctx, c.SecretRef); err == nil {
			for _, k := range []string{"verify_token", "display_phone_number", "verified_name", "quality_rating", "number_status", "webhook_subscribed"} {
				if cred.Fields[k] != "" {
					v.Displays[k] = cred.Fields[k]
				}
			}
		}
	}
	return v
}

func randomHex(n int) (string, error) {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

func (s *MetaConnectionService) CreateConnection(ctx context.Context, req ConnectionCreateRequest) (ConnectionView, error) {
	if req.Provider != "" && req.Provider != s.descriptor.ID {
		return ConnectionView{}, ErrProviderNotFound
	}
	tc, err := s.authorize(ctx)
	if err != nil {
		return ConnectionView{}, err
	}
	phoneID, wabaID := strings.TrimSpace(req.Inputs["phone_number_id"]), strings.TrimSpace(req.Inputs["waba_id"])
	token, secret := strings.TrimSpace(req.Inputs["access_token"]), strings.TrimSpace(req.Inputs["app_secret"])
	switch {
	case !metaDigits.MatchString(phoneID):
		return ConnectionView{}, fmt.Errorf("%w: phone_number_id must be digits", ErrInvalidCredentials)
	case !metaDigits.MatchString(wabaID):
		return ConnectionView{}, fmt.Errorf("%w: waba_id must be digits", ErrInvalidCredentials)
	case len(token) < 20 || len(token) > 1000 || strings.ContainsAny(token, " \t\r\n"):
		return ConnectionView{}, fmt.Errorf("%w: access_token looks invalid", ErrInvalidCredentials)
	case len(secret) < 16 || len(secret) > 200 || strings.ContainsAny(secret, " \t\r\n"):
		return ConnectionView{}, fmt.Errorf("%w: app_secret looks invalid", ErrInvalidCredentials)
	}
	if existing, err := s.conns.FindByExternalNumberID(ctx, s.descriptor.ID, phoneID); err == nil && existing != nil {
		return ConnectionView{}, ErrMetaNumberTaken
	}
	id := uuid.New()
	rnd, err := randomHex(24)
	if err != nil {
		return ConnectionView{}, fmt.Errorf("channel: generate verify token: %w", err)
	}
	now := time.Now().UTC()
	conn := &domain.ChannelConnection{
		ID: id, TenantID: tc.TenantID, Channel: domain.ChannelWhatsApp, Provider: s.descriptor.ID, ProviderKind: s.descriptor.Kind,
		// phone_number_id is the trusted key the webhook resolves the tenant by; the WABA id is the account.
		ExternalNumberID: phoneID, ExternalAccountID: wabaID,
		Status:       domain.ConnectionStatusPending,
		Capabilities: append([]domain.Capability(nil), s.descriptor.Capabilities...),
		CreatedAt:    now, UpdatedAt: now,
	}
	if err := s.conns.Store(ctx, conn); err != nil {
		if errors.Is(err, ports.ErrDuplicateConnection) {
			return ConnectionView{}, ErrMetaNumberTaken
		}
		return ConnectionView{}, err
	}
	ref, err := s.credentials.Store(ctx, conn.ID, ports.Credential{Fields: map[string]string{
		"access_token": token, "app_secret": secret, "verify_token": "omn-" + id.String() + "-" + rnd, "phone_number_id": phoneID, "waba_id": wabaID,
	}})
	if err != nil {
		return ConnectionView{}, err
	}
	conn.SecretRef = ref
	if err := s.conns.Update(ctx, conn); err != nil {
		return ConnectionView{}, err
	}
	// provider and ids only: never a credential field
	if err := s.audit.Record(ctx, "channel.connection_created", "channel_connection", conn.ID, map[string]any{"provider": conn.Provider, "waba_id": wabaID}); err != nil {
		return ConnectionView{}, err
	}
	return s.view(ctx, conn), nil
}

func (s *MetaConnectionService) load(ctx context.Context, tc *tenancydomain.TenantContext, id uuid.UUID) (*domain.ChannelConnection, error) {
	conn, err := s.conns.FindByID(ctx, id)
	if err != nil {
		return nil, err
	}
	if conn == nil || conn.TenantID != tc.TenantID || conn.Provider != s.descriptor.ID {
		return nil, ErrConnNotFound
	}
	return conn, nil
}

func (s *MetaConnectionService) List(ctx context.Context) ([]ConnectionView, error) {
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
		if c.Provider == s.descriptor.ID {
			out = append(out, s.view(ctx, c))
		}
	}
	return out, nil
}

func (s *MetaConnectionService) Get(ctx context.Context, id uuid.UUID) (ConnectionView, error) {
	tc, err := s.authorize(ctx)
	if err != nil {
		return ConnectionView{}, err
	}
	conn, err := s.load(ctx, tc, id)
	if err != nil {
		return ConnectionView{}, err
	}
	return s.view(ctx, conn), nil
}

// TestConnection asks the Graph API (read-only) about the number behind the stored token and persists the REAL result:
// active only when Meta answered, failed when it refused. Without a probe the connection stays pending: "connected"
// is never claimed without having spoken to Meta.
func (s *MetaConnectionService) TestConnection(ctx context.Context, id uuid.UUID) (ConnectionView, error) {
	return s.test(ctx, nil, id)
}

// TestConnectionShort is TestConnection touching the database only in short sessions (CP.09 R9): one reads and authorizes (the connection and the stored
// credential), the probe of the Graph API runs with NO connection held, and a new one re-authorizes and records the verdict; the number's facts are written back
// into the credential ONLY while the credential is still exactly the one the probe used (a token replaced meanwhile is never overwritten with the old one).
func (s *MetaConnectionService) TestConnectionShort(ctx context.Context, run SessionRunner, id uuid.UUID) (ConnectionView, error) {
	return s.test(ctx, run, id)
}

var _ ShortTestableConnectionManager = (*MetaConnectionService)(nil)

func sameFields(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if w, ok := b[k]; !ok || w != v {
			return false
		}
	}
	return true
}

func (s *MetaConnectionService) test(ctx context.Context, run SessionRunner, id uuid.UUID) (ConnectionView, error) {
	var (
		conn     *domain.ChannelConnection
		cred     ports.Credential
		loadedAt time.Time
	)
	if err := within(ctx, run, func(c context.Context) error {
		tc, err := s.authorize(c)
		if err != nil {
			return err
		}
		found, err := s.load(c, tc, id)
		if err != nil {
			return err
		}
		if s.probe == nil {
			return fmt.Errorf("%w: no probe for %s", ports.ErrNotConfigured, s.descriptor.ID)
		}
		cr, err := s.credentials.Resolve(c, found.SecretRef)
		if err != nil {
			return err
		}
		conn, cred, loadedAt = found, cr, found.UpdatedAt
		return nil
	}); err != nil {
		return ConnectionView{}, err
	}
	used := make(map[string]string, len(cred.Fields)) // what the probe was given: the credential as it stood when it was read
	for k, v := range cred.Fields {
		used[k] = v
	}

	info, probeErr := s.probe.Probe(ctx, cred.Fields["access_token"], conn.ExternalNumberID, conn.ExternalAccountID) // no session held when run != nil
	conn.Status = domain.ConnectionStatusActive
	outcome := "ok"
	if probeErr != nil {
		conn.Status, outcome = domain.ConnectionStatusFailed, "failed"
	}
	conn.UpdatedAt = time.Now().UTC()
	var out ConnectionView
	if err := within(ctx, run, func(c context.Context) error {
		if run != nil {
			if _, err := s.authorize(c); err != nil {
				return err
			}
		}
		if err := recordTestOutcome(c, s.conns, conn, loadedAt, run != nil); err != nil {
			return err
		}
		if probeErr == nil {
			// what the number says about itself is shown to the operator (not secret); the secrets stay as they were. With a short session the credential is
			// read again first: if it is not the one that was probed, nothing is written (the new one is tested on its own).
			current := cred
			if run != nil {
				var err error
				if current, err = s.credentials.Resolve(c, conn.SecretRef); err != nil {
					return err
				}
			}
			if run == nil || sameFields(used, current.Fields) {
				current.Fields["display_phone_number"], current.Fields["verified_name"] = info.DisplayPhoneNumber, info.VerifiedName
				current.Fields["quality_rating"], current.Fields["number_status"] = info.QualityRating, info.Status
				delete(current.Fields, "webhook_subscribed")
				if info.WebhookSubscribed != nil {
					current.Fields["webhook_subscribed"] = fmt.Sprintf("%t", *info.WebhookSubscribed)
				}
				if err := s.credentials.Rotate(c, conn.SecretRef, current); err != nil {
					return err
				}
			}
		}
		if err := s.audit.Record(c, "channel.connection_tested", "channel_connection", conn.ID, map[string]any{"provider": conn.Provider, "outcome": outcome}); err != nil {
			return err
		}
		out = s.view(c, conn)
		return nil
	}); err != nil {
		return ConnectionView{}, err
	}
	out.CheckedAt = conn.UpdatedAt
	if probeErr != nil {
		if errors.Is(probeErr, ports.ErrAuthentication) {
			return out, fmt.Errorf("%w: %v", ErrCredentialRejected, probeErr)
		}
		return out, probeErr
	}
	return out, nil
}
