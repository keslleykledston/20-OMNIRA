package adapters

import (
	"testing"

	"github.com/omnira/omnira/internal/intelligence/application"
	"github.com/omnira/omnira/internal/intelligence/ports"
)

// Migration 000208: a message stored while its group was still PENDING (group_pending_capture) feeds no intelligence
// job — the event is acknowledged (no error, the message exists) and nothing reads its content. An enabled group's
// message still gets its job, and promoting the group later lets a NEW event through.
func TestEnsureFromEventSkipsMessagesOfPendingGroups(t *testing.T) {
	e := newEnv(t)
	a := e.tenant()
	g := e.group(a.id)
	author := e.participant(a.id, g, "p1@lid", "Autor")
	e.exec(`UPDATE wa_groups SET reading_state='pending' WHERE id=$1`, g.group)
	pendingMsg := e.groupMessage(a.id, g, author, "capturada pendente", nil)
	store := NewPostgresJobStore(e.app)
	ref := ports.MessageRef{Kind: ports.KindGroup, ID: pendingMsg}

	created, err := store.EnsureFromEvent(e.ctx, ref, application.PipelineVersion)
	if err != nil || created {
		t.Fatalf("pending group message: created=%v err=%v, want no job and no error", created, err)
	}
	if n := e.count(`SELECT count(*) FROM intelligence_jobs WHERE group_message_id=$1`, pendingMsg); n != 0 {
		t.Fatalf("a pending group's message got %d intelligence jobs", n)
	}

	e.exec(`UPDATE wa_groups SET reading_state='enabled' WHERE id=$1`, g.group)
	enabledMsg := e.groupMessage(a.id, g, author, "depois de ativado", nil)
	if created, err := store.EnsureFromEvent(e.ctx, ports.MessageRef{Kind: ports.KindGroup, ID: enabledMsg}, application.PipelineVersion); err != nil || !created {
		t.Fatalf("enabled group message: created=%v err=%v", created, err)
	}
}
