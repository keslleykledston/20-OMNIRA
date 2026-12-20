package adapters

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/omnira/omnira/internal/channels/domain"
	"github.com/omnira/omnira/internal/channels/ports"
	"github.com/omnira/omnira/internal/platform/db"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/metric"
)

// PostgresCredentialStore stores only encrypted JSON. It intentionally does
// not expose a method that returns ciphertext to callers outside Resolve.
type PostgresCredentialStore struct {
	pool            *pgxpool.Pool
	cipher          ports.CredentialCipher
	resolutionTotal metric.Int64Counter
	resolutionError metric.Int64Counter
}

func NewPostgresCredentialStore(pool *pgxpool.Pool, cipher ports.CredentialCipher) ports.CredentialStore {
	meter := otel.Meter("omnira/channels")
	total, _ := meter.Int64Counter("credential_resolution_total")
	errors, _ := meter.Int64Counter("credential_resolution_error_total")
	return &PostgresCredentialStore{pool: pool, cipher: cipher, resolutionTotal: total, resolutionError: errors}
}

func (s *PostgresCredentialStore) Store(ctx context.Context, connectionID uuid.UUID, credential ports.Credential) (string, error) {
	payload, err := json.Marshal(credential.Fields)
	if err != nil {
		return "", fmt.Errorf("channel: marshal credential: %w", err)
	}
	ciphertext, err := s.cipher.Encrypt(payload)
	if err != nil {
		return "", fmt.Errorf("channel: encrypt credential: %w", err)
	}
	var id uuid.UUID
	err = db.QuerierFromContext(ctx, s.pool).QueryRow(ctx, `
		INSERT INTO channel_credentials (tenant_id, connection_id, ciphertext)
		SELECT tenant_id, id, $2 FROM channel_connections WHERE id = $1
		ON CONFLICT (connection_id) DO UPDATE SET ciphertext = EXCLUDED.ciphertext, updated_at = now()
		RETURNING id`, connectionID, ciphertext).Scan(&id)
	if err != nil {
		return "", fmt.Errorf("channel: store credential: %w", err)
	}
	return id.String(), nil
}

func (s *PostgresCredentialStore) Resolve(ctx context.Context, secretRef string) (ports.Credential, error) {
	s.resolutionTotal.Add(ctx, 1)
	id, err := uuid.Parse(secretRef)
	if err != nil {
		s.resolutionError.Add(ctx, 1)
		return ports.Credential{}, fmt.Errorf("channel: invalid secret ref: %w", err)
	}
	var ciphertext []byte
	err = db.QuerierFromContext(ctx, s.pool).QueryRow(ctx,
		`SELECT ciphertext FROM channel_credentials WHERE id = $1`, id).Scan(&ciphertext)
	if err != nil {
		s.resolutionError.Add(ctx, 1)
		return ports.Credential{}, fmt.Errorf("channel: resolve credential: %w", err)
	}
	payload, err := s.cipher.Decrypt(ciphertext)
	if err != nil {
		s.resolutionError.Add(ctx, 1)
		return ports.Credential{}, fmt.Errorf("channel: decrypt credential: %w", err)
	}
	var fields map[string]string
	if err := json.Unmarshal(payload, &fields); err != nil {
		s.resolutionError.Add(ctx, 1)
		return ports.Credential{}, fmt.Errorf("channel: decode credential: %w", err)
	}
	return ports.Credential{Fields: fields}, nil
}

// ResolveCiphertext implements ports.CiphertextResolver: the same decryption and decoding Resolve does, for a row the caller already holds.
func (s *PostgresCredentialStore) ResolveCiphertext(ciphertext []byte) (ports.Credential, error) {
	payload, err := s.cipher.Decrypt(ciphertext)
	if err != nil {
		return ports.Credential{}, fmt.Errorf("channel: decrypt credential: %w", err)
	}
	var fields map[string]string
	if err := json.Unmarshal(payload, &fields); err != nil {
		return ports.Credential{}, fmt.Errorf("channel: decode credential: %w", err)
	}
	return ports.Credential{Fields: fields}, nil
}

var _ ports.CiphertextResolver = (*PostgresCredentialStore)(nil)

func (s *PostgresCredentialStore) Rotate(ctx context.Context, secretRef string, credential ports.Credential) error {
	id, err := uuid.Parse(secretRef)
	if err != nil {
		return fmt.Errorf("channel: invalid secret ref: %w", err)
	}
	payload, err := json.Marshal(credential.Fields)
	if err != nil {
		return fmt.Errorf("channel: marshal credential: %w", err)
	}
	ciphertext, err := s.cipher.Encrypt(payload)
	if err != nil {
		return fmt.Errorf("channel: encrypt credential: %w", err)
	}
	result, err := db.QuerierFromContext(ctx, s.pool).Exec(ctx,
		`UPDATE channel_credentials SET ciphertext = $2, updated_at = now() WHERE id = $1`, id, ciphertext)
	if err != nil {
		return fmt.Errorf("channel: rotate credential: %w", err)
	}
	if result.RowsAffected() != 1 {
		return fmt.Errorf("channel: credential %s not found", id)
	}
	return nil
}

type PostgresChannelConnectionRepository struct{ pool *pgxpool.Pool }

func NewPostgresChannelConnectionRepository(pool *pgxpool.Pool) ports.ChannelConnectionRepository {
	return &PostgresChannelConnectionRepository{pool: pool}
}

// WahaWebhookConnectionResolver performs the unauthenticated callback lookup
// in an explicit system transaction. It derives tenant ownership from the
// persisted connection row; no tenant_id from webhook payload is accepted.
type WahaWebhookConnectionResolver struct {
	pool *pgxpool.Pool
	repo ports.ChannelConnectionRepository
}

type PostgresWebhookEventStore struct{ pool *pgxpool.Pool }

func NewPostgresWebhookEventStore(pool *pgxpool.Pool) ports.WebhookEventStore {
	return &PostgresWebhookEventStore{pool: pool}
}

func (s *PostgresWebhookEventStore) MarkReceived(ctx context.Context, connection domain.ChannelConnection, providerEventID, eventType, payloadDigest string) (bool, error) {
	var id uuid.UUID
	err := db.QuerierFromContext(ctx, s.pool).QueryRow(ctx, `
		INSERT INTO channel_webhook_events
			(tenant_id, connection_id, provider, provider_event_id, event_type, payload_digest)
		SELECT tenant_id, id, provider, $2, $3, $4
		FROM channel_connections
		WHERE id = $1
		ON CONFLICT (connection_id, provider_event_id) DO NOTHING
		RETURNING id`, connection.ID, providerEventID, eventType, payloadDigest).Scan(&id)
	if err == pgx.ErrNoRows {
		var exists bool
		if lookupErr := db.QuerierFromContext(ctx, s.pool).QueryRow(ctx,
			`SELECT EXISTS(SELECT 1 FROM channel_connections WHERE id = $1)`, connection.ID).Scan(&exists); lookupErr != nil {
			return false, fmt.Errorf("channel: verify webhook connection: %w", lookupErr)
		}
		if !exists {
			return false, fmt.Errorf("channel: webhook connection not eligible")
		}
		return true, nil
	}
	if err != nil {
		return false, fmt.Errorf("channel: reserve webhook event: %w", err)
	}
	return false, nil
}

func NewWahaWebhookConnectionResolver(pool *pgxpool.Pool, repo ports.ChannelConnectionRepository) *WahaWebhookConnectionResolver {
	return &WahaWebhookConnectionResolver{pool: pool, repo: repo}
}

func (r *WahaWebhookConnectionResolver) ResolveWahaConnection(ctx context.Context, connectionToken string) (*domain.ChannelConnection, error) {
	id, err := uuid.Parse(connectionToken)
	if err != nil {
		return nil, fmt.Errorf("channel: invalid WAHA connection token")
	}
	var connection *domain.ChannelConnection
	err = db.WithTenantSession(ctx, r.pool, uuid.Nil, true, func(systemCtx context.Context) error {
		var lookupErr error
		connection, lookupErr = r.repo.FindByID(systemCtx, id)
		return lookupErr
	})
	if err != nil {
		return nil, err
	}
	// a removed connection (revoked, ADR-0063) receives nothing: a late callback of its deleted session is refused like an unknown one
	if connection == nil || connection.Provider != domain.ProviderWAHA || connection.ProviderKind != domain.ProviderKindUnofficial ||
		connection.Status == domain.ConnectionStatusRevoked {
		return nil, fmt.Errorf("channel: unknown WAHA connection")
	}
	return connection, nil
}

// MetaWebhookConnectionResolver resolves the connection for an unauthenticated
// Meta callback from the trusted phone_number_id, in an explicit system session.
// Tenant ownership comes from the persisted row, never from the payload.
type MetaWebhookConnectionResolver struct {
	pool *pgxpool.Pool
	repo ports.ChannelConnectionRepository
}

func NewMetaWebhookConnectionResolver(pool *pgxpool.Pool, repo ports.ChannelConnectionRepository) *MetaWebhookConnectionResolver {
	return &MetaWebhookConnectionResolver{pool: pool, repo: repo}
}

func (r *MetaWebhookConnectionResolver) ResolveInboundConnection(ctx context.Context, providerName, externalNumberID string) (*domain.ChannelConnection, error) {
	if providerName != domain.ProviderMetaCloud {
		return nil, fmt.Errorf("channel: unsupported provider for Meta resolver")
	}
	var connection *domain.ChannelConnection
	err := db.WithTenantSession(ctx, r.pool, uuid.Nil, true, func(systemCtx context.Context) error {
		var lookupErr error
		connection, lookupErr = r.repo.FindByExternalNumberID(systemCtx, providerName, externalNumberID)
		return lookupErr
	})
	if err != nil {
		return nil, err
	}
	if connection == nil || connection.Provider != domain.ProviderMetaCloud || connection.ProviderKind != domain.ProviderKindOfficial {
		return nil, fmt.Errorf("channel: unknown Meta connection")
	}
	return connection, nil
}

func (r *PostgresChannelConnectionRepository) Store(ctx context.Context, c *domain.ChannelConnection) error {
	caps, err := json.Marshal(c.Capabilities)
	if err != nil {
		return fmt.Errorf("channel: marshal capabilities: %w", err)
	}
	_, err = db.QuerierFromContext(ctx, r.pool).Exec(ctx, `
		INSERT INTO channel_connections
		(id, tenant_id, channel, provider, provider_kind, external_account_id,
		 external_number_id, provider_session_ref, status, capabilities, secret_ref,
		 risk_acknowledged_at, risk_acknowledged_by, created_at, updated_at, label, notice)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17)
		ON CONFLICT (id) DO UPDATE SET updated_at = EXCLUDED.updated_at`,
		c.ID, c.TenantID, string(c.Channel), c.Provider, string(c.ProviderKind),
		c.ExternalAccountID, c.ExternalNumberID, c.ProviderSessionRef, string(c.Status), caps,
		nullableUUID(c.SecretRef), c.RiskAcknowledgedAt, c.RiskAcknowledgedBy, c.CreatedAt, c.UpdatedAt, c.Label, c.Notice)
	var pg *pgconn.PgError
	if errors.As(err, &pg) && pg.Code == "23505" {
		return ports.ErrDuplicateConnection
	}
	return err
}

func (r *PostgresChannelConnectionRepository) FindByID(ctx context.Context, id uuid.UUID) (*domain.ChannelConnection, error) {
	return r.find(ctx, `WHERE id = $1`, id)
}

func (r *PostgresChannelConnectionRepository) FindByExternalNumberID(ctx context.Context, provider, externalNumberID string) (*domain.ChannelConnection, error) {
	return r.find(ctx, `WHERE provider = $1 AND external_number_id = $2`, provider, externalNumberID)
}

func (r *PostgresChannelConnectionRepository) FindByTenant(ctx context.Context, tenantID uuid.UUID) ([]*domain.ChannelConnection, error) {
	rows, err := db.QuerierFromContext(ctx, r.pool).Query(ctx, connectionSelect+` WHERE tenant_id = $1 ORDER BY created_at DESC`, tenantID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []*domain.ChannelConnection
	for rows.Next() {
		c, err := scanConnection(rows)
		if err != nil {
			return nil, err
		}
		result = append(result, c)
	}
	return result, rows.Err()
}

func (r *PostgresChannelConnectionRepository) Update(ctx context.Context, c *domain.ChannelConnection) error {
	caps, err := json.Marshal(c.Capabilities)
	if err != nil {
		return fmt.Errorf("channel: marshal capabilities: %w", err)
	}
	// Only mutable fields; tenant_id/provider/external ids are immutable. RLS
	// scopes the row to the caller's tenant.
	result, err := db.QuerierFromContext(ctx, r.pool).Exec(ctx, `
		UPDATE channel_connections
		SET status = $2, capabilities = $3, secret_ref = $4, provider_session_ref = $5,
		    risk_acknowledged_at = $6, risk_acknowledged_by = $7, external_account_id = $8, label = $9, notice = $10, updated_at = now()
		WHERE id = $1`,
		c.ID, string(c.Status), caps, nullableUUID(c.SecretRef), c.ProviderSessionRef,
		c.RiskAcknowledgedAt, c.RiskAcknowledgedBy, c.ExternalAccountID, c.Label, c.Notice)
	if err != nil {
		return fmt.Errorf("channel: update connection: %w", err)
	}
	if result.RowsAffected() != 1 {
		return fmt.Errorf("channel: connection %s not found", c.ID)
	}
	return nil
}

// UpdateStatusIfUnchanged implements application.ConnectionStatusUpdater: it writes ONLY the status (never the secret reference, capabilities or any other field a
// stale copy of the row would carry) and only while updated_at is still the value that was read. RLS scopes the row to the caller's tenant.
func (r *PostgresChannelConnectionRepository) UpdateStatusIfUnchanged(ctx context.Context, id uuid.UUID, status domain.ConnectionStatus, expectedUpdatedAt time.Time) (bool, error) {
	result, err := db.QuerierFromContext(ctx, r.pool).Exec(ctx,
		`UPDATE channel_connections SET status = $2, updated_at = now() WHERE id = $1 AND updated_at = $3`, id, string(status), expectedUpdatedAt)
	if err != nil {
		return false, fmt.Errorf("channel: update connection status: %w", err)
	}
	return result.RowsAffected() == 1, nil
}

const connectionSelect = `SELECT id, tenant_id, channel, provider, provider_kind,
 external_account_id, external_number_id, provider_session_ref, status, capabilities,
 secret_ref, risk_acknowledged_at, risk_acknowledged_by, created_at, updated_at, label, notice FROM channel_connections`

func (r *PostgresChannelConnectionRepository) find(ctx context.Context, suffix string, args ...any) (*domain.ChannelConnection, error) {
	row := db.QuerierFromContext(ctx, r.pool).QueryRow(ctx, connectionSelect+" "+suffix, args...)
	c, err := scanConnection(row)
	if err == pgx.ErrNoRows {
		return nil, nil
	}
	return c, err
}

type rowScanner interface{ Scan(...any) error }

func scanConnection(row rowScanner) (*domain.ChannelConnection, error) {
	c := &domain.ChannelConnection{}
	var channel, kind, status string
	var caps []byte
	var secretRef *uuid.UUID
	if err := row.Scan(&c.ID, &c.TenantID, &channel, &c.Provider, &kind, &c.ExternalAccountID,
		&c.ExternalNumberID, &c.ProviderSessionRef, &status, &caps, &secretRef, &c.RiskAcknowledgedAt,
		&c.RiskAcknowledgedBy, &c.CreatedAt, &c.UpdatedAt, &c.Label, &c.Notice); err != nil {
		return nil, err
	}
	c.Channel, c.ProviderKind, c.Status = domain.Channel(channel), domain.ProviderKind(kind), domain.ConnectionStatus(status)
	if err := json.Unmarshal(caps, &c.Capabilities); err != nil {
		return nil, fmt.Errorf("channel: unmarshal capabilities: %w", err)
	}
	if secretRef != nil {
		c.SecretRef = secretRef.String()
	}
	return c, nil
}

func nullableUUID(ref string) *uuid.UUID {
	if ref == "" {
		return nil
	}
	id, err := uuid.Parse(ref)
	if err != nil {
		return nil
	}
	return &id
}
