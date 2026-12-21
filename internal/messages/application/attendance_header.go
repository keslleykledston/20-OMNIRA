package application

import (
	"context"

	"github.com/google/uuid"
	channeldomain "github.com/omnira/omnira/internal/channels/domain"
	"github.com/omnira/omnira/internal/messages/ports"
)

// withAttendanceHeader (E1.3, docs/product/PILOT-K3G-E1-CABECALHO-DE-ATENDIMENTO.md) records on the send context the name and the company
// line this message leaves with. It is called only for what a person typed in the composer (text, or a file with a caption) and only a
// WhatsApp line connected by QR code (WAHA) carries a header: the official Cloud API line does not in this stage.
//
// The values are a COPY taken now: the message keeps them, so a retry of the delivery, or a replay of the same Idempotency-Key after the
// registration changed, still uses the name of the first send (the insert never overwrites an existing message).
func (s *Sender) withAttendanceHeader(ctx context.Context, actor uuid.UUID, sc *ports.SendContext) error {
	identities, ok := s.store.(ports.AttendanceIdentities)
	if !ok || sc.Provider != channeldomain.ProviderWAHA {
		return nil
	}
	id, err := identities.LoadAttendanceIdentity(ctx, actor)
	if err != nil {
		return err
	}
	if !id.Enabled {
		return nil
	}
	name := channeldomain.CleanAttendanceName(id.Name)
	if name == "" {
		name = channeldomain.CleanAttendanceName(id.FullName)
	}
	if name == "" {
		return nil // nobody to name: the company's line never goes alone
	}
	sc.AttendanceName, sc.AttendanceHeader = name, channeldomain.CleanAttendanceHeader(id.Header)
	return nil
}
