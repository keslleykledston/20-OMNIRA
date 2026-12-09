package provisioning

// Deactivating a person on the whole platform (ADR-0038; docs/product/AUDIT-AUTH-ONBOARDING-ADMIN.md priority 3). Revoking a membership
// takes a person out of ONE company; this takes them out of OMNIRA: users.status = inactive (session_account_active, migration 000103,
// then refuses every browser session of theirs, and user_is_active every Hub access), every open browser session and app installation
// revoked at once (the next request and the next SSE recheck are refused), the sign-in account turned off at the identity provider, all
// in one audited transaction. Memberships, grants and history are kept: reactivating gives back the same access (with a new sign-in).
//
// Who: a platform operator (the panel, WithActor) or the operator tool (hubctl, no actor). An operator cannot deactivate themselves, and an
// active operator is first revoked with hubctl (nobody locks the platform out by accident from a screen).

import (
	"context"
	"errors"
	"log"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	platformdb "github.com/omnira/omnira/internal/platform/db"
)

// SignInSwitch turns the person's sign-in account at the identity provider off and on (tenancy's KeycloakLogins.SetAccountEnabled).
type SignInSwitch interface {
	SetAccountEnabled(ctx context.Context, email string, enabled bool) (changed bool, err error)
}

// PersonStatus is what a deactivation or reactivation did. SignIn: disabled | enabled | unchanged (already so, or no account at the
// identity provider) | failed (OMNIRA's part is done; turn the account off in Keycloak by hand) | not_configured (no adapter).
type PersonStatus struct {
	UserID          uuid.UUID `json:"user_id"`
	Email           string    `json:"email"`
	Status          string    `json:"status"`
	SessionsRevoked int       `json:"sessions_revoked"`
	DevicesRevoked  int       `json:"devices_revoked"`
	SignIn          string    `json:"sign_in"`
}

// SetPersonActive deactivates (active=false) or reactivates a person. See the file comment.
func (s *Service) SetPersonActive(ctx context.Context, user uuid.UUID, active bool, idp SignInSwitch) (PersonStatus, error) {
	res := PersonStatus{UserID: user}
	err := s.tx(ctx, func(c context.Context, q platformdb.Querier) error {
		actor := actorOf(c)
		if actor != uuid.Nil {
			var ok bool
			if err := q.QueryRow(c, `SELECT is_platform_operator($1)`, actor).Scan(&ok); err != nil {
				return err
			}
			if !ok {
				return ErrForbidden
			}
			if actor == user && !active {
				return invalid("you cannot deactivate yourself")
			}
		}
		var from string
		err := q.QueryRow(c, `SELECT status, COALESCE(email, '') FROM users WHERE id = $1 FOR UPDATE`, user).Scan(&from, &res.Email)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		if !active {
			var operator bool
			if err := q.QueryRow(c, `SELECT EXISTS (SELECT 1 FROM platform_operators WHERE user_id = $1 AND status = 'active')`, user).Scan(&operator); err != nil {
				return err
			}
			if operator {
				return invalid("this person is an active platform operator; revoke that first (omnira-hubctl platform-operator revoke)")
			}
		}
		res.Status = "active"
		if !active {
			res.Status = "inactive"
		}
		if _, err := q.Exec(c, `UPDATE users SET status = $2, updated_at = now() WHERE id = $1`, user, res.Status); err != nil {
			return err
		}
		if !active {
			if err := revokeCredentials(c, q, user, &res); err != nil {
				return err
			}
		}
		res.SignIn = switchSignIn(c, idp, res.Email, active)
		action := "platform.person.reactivated"
		if !active {
			action = "platform.person.deactivated"
		}
		return s.audit(c, q, nil, action, "user", user, map[string]any{"user_id": user, "from": from, "to": res.Status,
			"sessions_revoked": res.SessionsRevoked, "devices_revoked": res.DevicesRevoked, "sign_in": res.SignIn})
	})
	if err != nil {
		return PersonStatus{}, err
	}
	return res, nil
}

// revokeCredentials ends every open browser session and app installation of the person (the same columns logout and the device admin
// write; reason 'admin').
func revokeCredentials(c context.Context, q platformdb.Querier, user uuid.UUID, res *PersonStatus) error {
	tag, err := q.Exec(c, `UPDATE auth_sessions SET revoked_at = now() WHERE user_id = $1 AND revoked_at IS NULL`, user)
	if err != nil {
		return err
	}
	res.SessionsRevoked = int(tag.RowsAffected())
	if _, err := q.Exec(c, `UPDATE auth_families SET revoked_at = now(), revoked_reason = 'admin' WHERE user_id = $1 AND revoked_at IS NULL`, user); err != nil {
		return err
	}
	tag, err = q.Exec(c, `UPDATE auth_devices SET revoked_at = now(), revoked_reason = 'admin' WHERE user_id = $1 AND revoked_at IS NULL`, user)
	if err != nil {
		return err
	}
	res.DevicesRevoked = int(tag.RowsAffected())
	_, err = q.Exec(c, `DELETE FROM auth_access_tokens WHERE user_id = $1`, user)
	return err
}

// switchSignIn turns the sign-in account off or on. Its failure never undoes OMNIRA's part: the person is already shut out here.
func switchSignIn(c context.Context, idp SignInSwitch, email string, enabled bool) string {
	if idp == nil {
		return "not_configured"
	}
	if email == "" {
		return "unchanged"
	}
	changed, err := idp.SetAccountEnabled(c, email, enabled)
	switch {
	case err != nil:
		log.Printf("provisioning: sign-in account not switched (enabled=%v): %v", enabled, err)
		return "failed"
	case !changed:
		return "unchanged"
	case enabled:
		return "enabled"
	default:
		return "disabled"
	}
}
