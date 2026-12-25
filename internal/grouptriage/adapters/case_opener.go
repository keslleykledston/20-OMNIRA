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

// OpenGroupCase opens the occurrence tied directly to the group conversation (no service session).
func (o *CaseOpener) OpenGroupCase(ctx context.Context, title string, conversation uuid.UUID, key string) (uuid.UUID, bool, error) {
	res, err := o.svc.OpenCase(ctx, servicectxdomain.CaseOpenInput{Title: title, ConversationID: &conversation, IdempotencyKey: key})
	if err != nil {
		switch {
		case errors.Is(err, servicectxdomain.ErrForbidden):
			return uuid.Nil, false, domain.ErrForbidden
		case errors.Is(err, servicectxdomain.ErrNotFound):
			return uuid.Nil, false, domain.ErrNotFound
		case errors.Is(err, servicectxdomain.ErrInvalid), errors.Is(err, servicectxdomain.ErrIdempotencyMismatch):
			return uuid.Nil, false, domain.ErrInvalid
		}
		return uuid.Nil, false, err
	}
	return res.Case.ID, res.Replay, nil
}
