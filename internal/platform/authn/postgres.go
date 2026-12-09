package authn

import (
	"context"
	"errors"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	platformdb "github.com/omnira/omnira/internal/platform/db"
)

type PostgresIdentityResolver struct {
	pool *pgxpool.Pool
	// afterProvision, when set, runs after every successful sign-in provisioning, outside its transaction. It must never
	// block or fail a sign-in: its errors are logged and dropped.
	afterProvision func(ctx context.Context, userID uuid.UUID)
}

// WithAfterProvision registers a hook for "this person just signed in" (used to apply Hub authorizations written for their e-mail).
func (r *PostgresIdentityResolver) WithAfterProvision(fn func(ctx context.Context, userID uuid.UUID)) *PostgresIdentityResolver {
	r.afterProvision = fn
	return r
}

func NewPostgresIdentityResolver(pool *pgxpool.Pool) *PostgresIdentityResolver {
	return &PostgresIdentityResolver{pool: pool}
}

// users.external_subject predates the multi-IdP model of migration 000028 and
// is UNIQUE, so storing a bare subject collides when two issuers emit the same
// one. It is legacy compatibility only — user_identities is the canonical
// identity for authentication.
func legacyExternalSubject(issuer, subject string) string { return issuer + "|" + subject }

// ResolveUserID maps a validated OIDC identity to its user. The identity is
// (issuer, subject) — two IdPs may issue the same subject for different people,
// so the subject alone is not an identity.
//
// It runs on every authenticated request, so unlike ResolveIdentity it writes
// nothing: touching last_login_at here would mean a write per request.
func (r *PostgresIdentityResolver) ResolveUserID(ctx context.Context, issuer, subject string) (uuid.UUID, error) {
	var id uuid.UUID
	err := platformdb.WithTenantSession(ctx, r.pool, uuid.Nil, true, func(scoped context.Context) error {
		return platformdb.QuerierFromContext(scoped, r.pool).QueryRow(scoped, `
			SELECT u.id FROM user_identities i
			JOIN users u ON u.id = i.user_id
			WHERE i.issuer=$1 AND i.subject=$2 AND u.status='active'`, issuer, subject).Scan(&id)
	})
	if err == pgx.ErrNoRows {
		return uuid.Nil, errors.New("identity not provisioned")
	}
	return id, err
}

func (r *PostgresIdentityResolver) SessionProfile(ctx context.Context, userID uuid.UUID) (SessionProfile, error) {
	var profile SessionProfile
	err := platformdb.WithTenantSession(ctx, r.pool, uuid.Nil, true, func(scoped context.Context) error {
		q := platformdb.QuerierFromContext(scoped, r.pool)
		err := q.QueryRow(scoped, `
		SELECT u.id::text, COALESCE(u.email,''), COALESCE(u.display_name,''), t.id::text, t.legal_name
		FROM users u
		JOIN memberships m ON m.user_id=u.id AND m.status='active'
		JOIN tenants t ON t.id=m.tenant_id AND t.status='active'
		WHERE u.id=$1 AND u.status='active'
		ORDER BY m.created_at, t.id
		LIMIT 1`, userID).Scan(&profile.User.ID, &profile.User.Email, &profile.User.Name, &profile.Tenant.ID, &profile.Tenant.Name)
		if !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		// No company of their own. A person who belongs to a LIVE Service Hub still has a place (the instances the Hub delegated to them); anyone else has none.
		// (The Hub relationship is what authorizes every later request; this only lets the sign-in finish instead of ending in "Sem Acesso".)
		profile = SessionProfile{}
		err = q.QueryRow(scoped, `
		SELECT u.id::text, COALESCE(u.email,''), COALESCE(u.display_name,'')
		FROM users u
		WHERE u.id=$1 AND u.status='active'
		  AND EXISTS (SELECT 1 FROM hub_memberships hm JOIN service_hubs h ON h.id=hm.hub_id AND h.status='active' WHERE hm.user_id=u.id)`, userID).
			Scan(&profile.User.ID, &profile.User.Email, &profile.User.Name)
		if err == nil {
			profile.HubOnly = true
		}
		return err
	})
	return profile, err
}

// ResolveIdentity reconciles issuer+subject to an active user, and updates last_login_at.
// Returns error if identity is not found or user is inactive.
func (r *PostgresIdentityResolver) ResolveIdentity(ctx context.Context, issuer, subject string) (uuid.UUID, error) {
	var userID uuid.UUID
	err := platformdb.WithTenantSession(ctx, r.pool, uuid.Nil, true, func(scoped context.Context) error {
		q := platformdb.QuerierFromContext(scoped, r.pool)
		if err := q.QueryRow(scoped, `
			SELECT user_id FROM user_identities
			WHERE issuer=$1 AND subject=$2
		`, issuer, subject).Scan(&userID); err == pgx.ErrNoRows {
			return errors.New("identity not found")
		} else if err != nil {
			return err
		}
		if _, err := q.Exec(scoped, `
			UPDATE user_identities SET last_login_at=NOW()
			WHERE issuer=$1 AND subject=$2
		`, issuer, subject); err != nil {
			return err
		}
		var status string
		if err := q.QueryRow(scoped, `SELECT status FROM users WHERE id=$1`, userID).Scan(&status); err != nil {
			return err
		}
		if status != "active" {
			return errors.New("user is not active")
		}
		return nil
	})
	return userID, err
}

// ProvisionIdentity creates or updates a UserIdentity, and returns the user ID.
// Idempotent: same issuer+subject always maps to the same user.
// Email/display_name are attributes and are updated on each login.
func (r *PostgresIdentityResolver) ProvisionIdentity(ctx context.Context, issuer, subject, email, displayName string, emailVerified bool) (uuid.UUID, error) {
	var userID uuid.UUID
	// applyAuthorizations: whether this sign-in may bring along what was authorized for the person's e-mail (afterProvision). It is a NEW identity, or an existing
	// one signing in with the SAME verified address it already had (so a failed application is retried). An existing identity whose address CHANGED at the identity
	// provider does not: otherwise anybody able to edit their own address there could take the address an administrator authorized for somebody else (Codex pre-gate).
	applyAuthorizations := false
	err := platformdb.WithTenantSession(ctx, r.pool, uuid.Nil, true, func(scoped context.Context) error {
		q := platformdb.QuerierFromContext(scoped, r.pool)
		var wasEmail string
		var wasVerified bool
		if err := q.QueryRow(scoped, `
			SELECT user_id, COALESCE(email, ''), COALESCE(email_verified, false) FROM user_identities WHERE issuer=$1 AND subject=$2
		`, issuer, subject).Scan(&userID, &wasEmail, &wasVerified); err == nil {
			// the SAME address, verified now: this is also the retry of an application that failed at an earlier sign-in (it is idempotent and applies only what is still pending)
			applyAuthorizations = emailVerified && strings.EqualFold(strings.TrimSpace(wasEmail), strings.TrimSpace(email))
			_ = wasVerified
			if _, err := q.Exec(scoped, `
				UPDATE user_identities
				SET email=$3, display_name=$4, email_verified=$5, last_login_at=NOW()
				WHERE issuer=$1 AND subject=$2
			`, issuer, subject, email, displayName, emailVerified); err != nil {
				return err
			}
			// Os atributos vêm do IdP a cada login e users é o que o resto da
			// aplicação lê (SessionProfile, lista de agentes), então a linha de
			// users acompanha a identidade em vez de congelar no primeiro login.
			if _, err := q.Exec(scoped, `
				UPDATE users SET email=$2, display_name=$3, updated_at=NOW() WHERE id=$1
			`, userID, email, displayName); err != nil {
				return err
			}
			return nil
		} else if err != pgx.ErrNoRows {
			return err
		}
		userID = uuid.New()
		applyAuthorizations = true
		if _, err := q.Exec(scoped, `
			INSERT INTO users(id, external_subject, email, display_name, status)
			VALUES ($1, $2, $3, $4, 'active')
		`, userID, legacyExternalSubject(issuer, subject), email, displayName); err != nil {
			return err
		}
		if _, err := q.Exec(scoped, `
			INSERT INTO user_identities(user_id, issuer, subject, email, display_name, email_verified, last_login_at)
			VALUES ($1, $2, $3, $4, $5, $6, NOW())
		`, userID, issuer, subject, email, displayName, emailVerified); err != nil {
			return err
		}
		return nil
	})
	if err == nil && applyAuthorizations && r.afterProvision != nil {
		r.afterProvision(ctx, userID)
	}
	return userID, err
}

// RequiresAdminMFA: whether the person administers something in OMNIRA and so signs in with a second factor (oidc_admin_mfa.go): an
// active platform operator, an active tenant_admin membership, a Hub administrator, or someone with a pending, unexpired tenant_admin
// invitation to their address (so a new administrator registers the authenticator at their very first access, before accepting).
// Read in a system session: it is about the person signing in, never chosen by the request.
func (r *PostgresIdentityResolver) RequiresAdminMFA(ctx context.Context, userID uuid.UUID) (bool, error) {
	var required bool
	err := platformdb.WithTenantSession(ctx, r.pool, uuid.Nil, true, func(scoped context.Context) error {
		return platformdb.QuerierFromContext(scoped, r.pool).QueryRow(scoped, `
			SELECT EXISTS (SELECT 1 FROM platform_operators WHERE user_id = $1 AND status = 'active')
			    OR EXISTS (SELECT 1 FROM memberships m JOIN roles r ON r.id = m.role_id
			               WHERE m.user_id = $1 AND m.status = 'active' AND r.key = 'tenant_admin' AND r.tenant_id IS NULL)
			    OR EXISTS (SELECT 1 FROM hub_memberships hm JOIN roles r ON r.id = hm.role_id
			               WHERE hm.user_id = $1 AND r.key = 'hub_admin' AND r.tenant_id IS NULL)
			    OR EXISTS (SELECT 1 FROM membership_invitations i JOIN roles r ON r.id = i.role_id JOIN users u ON u.id = $1
			               WHERE i.status = 'pending' AND i.expires_at > now() AND r.key = 'tenant_admin' AND r.tenant_id IS NULL
			                 AND u.email IS NOT NULL AND lower(i.email) = lower(u.email))`, userID).Scan(&required)
	})
	return required, err
}
