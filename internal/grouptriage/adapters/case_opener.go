package adapters

import (
	"context"
	"errors"

	"github.com/google/uuid"
	"github.com/omnira/omnira/internal/grouptriage/application"
	"github.com/omnira/omnira/internal/grouptriage/domain"
	servicectxapp "github.com/omnira/omnira/internal/servicectx/application"
	servicectxdomain "github.com/omnira/omnira/internal/servicectx/domain"
)

// CaseOpener opens the occurrence of a new subject through the service module. The module reads the session of the person who accepted the suggestion (their service.create and,
// for a group, their group.read): the AI and the suggestion never hold a permission of their own.
type CaseOpener struct{ svc *servicectxapp.Service }

var _ application.CaseOpener = (*CaseOpener)(nil)

func NewCaseOpener(svc *servicectxapp.Service) *CaseOpener { return &CaseOpener{svc: svc} }

func (o *CaseOpener) OpenCase(ctx context.Context, title string, sessionID uuid.UUID, key string) (uuid.UUID, error) {
	res, err := o.svc.OpenCase(ctx, servicectxdomain.CaseOpenInput{Title: title, SessionID: &sessionID, IdempotencyKey: key})
	if err != nil {
		switch {
		case errors.Is(err, servicectxdomain.ErrForbidden):
			return uuid.Nil, domain.ErrForbidden
		case errors.Is(err, servicectxdomain.ErrNotFound):
			return uuid.Nil, domain.ErrNotFound
		case errors.Is(err, servicectxdomain.ErrInvalid), errors.Is(err, servicectxdomain.ErrIdempotencyMismatch):
			return uuid.Nil, domain.ErrInvalid
		}
		return uuid.Nil, err
	}
	return res.Case.ID, nil
}
