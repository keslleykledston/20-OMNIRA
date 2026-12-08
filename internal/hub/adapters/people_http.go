package adapters

import (
	"errors"
	"log"
	"net/http"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/omnira/omnira/internal/hub/provisioning"
	"github.com/omnira/omnira/internal/platform/authn"
	platformdb "github.com/omnira/omnira/internal/platform/db"
	"github.com/omnira/omnira/internal/platform/ratelimit"
)

// PeopleHandler lets a platform operator (ADR-0038) deactivate a person on the whole platform and reactivate them
// (provisioning.SetPersonActive: users.status, every session and app installation, the Keycloak account, audit). Anybody else gets the
// uniform 404 of the platform-wide handlers: the route neither confirms that it exists nor who the operators are.
type PeopleHandler struct {
	pool *pgxpool.Pool
	svc  *provisioning.Service
	idp  provisioning.SignInSwitch
}

// NewPeopleHandler: idp is nil when OMNIRA does not manage the Keycloak accounts (the answer then says sign_in=not_configured).
func NewPeopleHandler(pool *pgxpool.Pool, idp provisioning.SignInSwitch) (*PeopleHandler, error) {
	svc, err := provisioning.New(pool, "omnira-admin-console")
	if err != nil {
		return nil, err
	}
	return &PeopleHandler{pool: pool, svc: svc, idp: idp}, nil
}

// Deactivate — POST /api/v1/platform/people/deactivate {"email": "..."}
func (h *PeopleHandler) Deactivate(w http.ResponseWriter, r *http.Request) { h.set(w, r, false) }

// Reactivate — POST /api/v1/platform/people/reactivate {"email": "..."}
func (h *PeopleHandler) Reactivate(w http.ResponseWriter, r *http.Request) { h.set(w, r, true) }

func (h *PeopleHandler) set(w http.ResponseWriter, r *http.Request, active bool) {
	principal, err := authn.FromContext(r.Context())
	if err != nil || principal.UserID == uuid.Nil {
		httpError(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	if !ratelimit.EnforceUser(w, r, principal.UserID) {
		return
	}
	// asked first in the caller's own RLS session (the function answers only about the session user); the service asks again inside its transaction
	isOp, err := provisioning.IsPlatformOperator(r.Context(), platformdb.QuerierFromContext(r.Context(), h.pool), principal.UserID)
	if err != nil {
		httpError(w, "internal server error", http.StatusInternalServerError)
		return
	}
	if !isOp {
		httpError(w, "not found", http.StatusNotFound)
		return
	}
	var body struct {
		Email string `json:"email"`
	}
	if !decodeWrite(w, r, &body) {
		return
	}
	user, err := h.svc.FindUserByEmail(r.Context(), body.Email)
	if err == nil {
		var res provisioning.PersonStatus
		if res, err = h.svc.SetPersonActive(provisioning.WithActor(r.Context(), principal.UserID), user, active, h.idp); err == nil {
			writeJSON(w, res)
			return
		}
	}
	switch {
	case errors.Is(err, provisioning.ErrForbidden):
		httpError(w, "not found", http.StatusNotFound)
	case errors.Is(err, provisioning.ErrNotFound):
		httpError(w, "no account with this e-mail", http.StatusUnprocessableEntity)
	case errors.Is(err, provisioning.ErrInvalid):
		httpError(w, err.Error(), http.StatusUnprocessableEntity)
	default:
		log.Printf("platform people: %v", err)
		httpError(w, "internal server error", http.StatusInternalServerError)
	}
}
