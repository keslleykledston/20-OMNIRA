package adapters

import (
	"testing"
	"time"

	"github.com/google/uuid"

	mediaports "github.com/omnira/omnira/internal/media/ports"
)

// CP.02 — the group capture media sweep follows the same single source of truth as the 1:1 media: the legacy window while the switch is off, the tenant's
// media_days when it is on, and a legal hold (tenant-wide, or on an attendance conversation of that group) always protects.
func TestGroupMediaSweepFollowsPolicyAndHonoursHolds(t *testing.T) {
	e := newEnv(t)
	tenant, conn := e.tenant()
	gHeld := e.group(tenant, conn, jid1, "Com retenção legal", true)
	gFree := e.group(tenant, conn, "120363000000000099@g.us", "Livre", true)
	mk := func(group uuid.UUID, ageDays int) uuid.UUID {
		m := e.groupMediaMessage(tenant, group, "/api/files/x.jpg", "image/jpeg")
		e.exec(`UPDATE wa_group_message_media SET status='clean', created_at = now() - make_interval(days => $2) WHERE group_message_id=$1`, m, ageDays)
		return m
	}
	eligible := func(on bool) map[uuid.UUID]bool {
		got, err := NewGroupMediaRepository(e.app).WithRetentionPolicy(on).ExpiredFiles(e.ctx, time.Now().Add(-60*24*time.Hour), 100)
		if err != nil {
			t.Fatal(err)
		}
		out := map[uuid.UUID]bool{}
		for _, w := range got {
			if w.TenantID == tenant {
				out[w.MessageID] = true
			}
		}
		return out
	}
	var _ mediaports.Work
	m100, m400 := mk(gFree, 100), mk(gFree, 400)
	e.exec(`INSERT INTO tenant_retention_policies(tenant_id, media_days, media_days_explicit) VALUES($1,365,true)`, tenant)

	if got := eligible(false); !got[m100] || !got[m400] {
		t.Fatalf("switch off keeps the 60-day window: %v", got)
	}
	if got := eligible(true); got[m100] || !got[m400] {
		t.Fatalf("switch on uses the tenant's 365 days: %v", got)
	}

	// A hold on an attendance conversation of gHeld protects gHeld's media only.
	mHeld := mk(gHeld, 400)
	conv := uuid.New()
	e.exec(`INSERT INTO conversations(id,tenant_id,wa_group_id,channel_connection_id,conversation_kind,title) VALUES($1,$2,$3,$4,'group','Com retenção legal')`, conv, tenant, gHeld, conn.ID)
	e.exec(`INSERT INTO retention_legal_holds(tenant_id,scope,conversation_id,reason) VALUES($1,'conversation',$2,'litígio em andamento')`, tenant, conv)
	for _, on := range []bool{false, true} {
		got := eligible(on)
		if got[mHeld] || !got[m400] {
			t.Fatalf("switch=%v: the group's hold must protect only that group's media: %v", on, got)
		}
	}
	// Tenant-wide hold protects everything.
	e.exec(`INSERT INTO retention_legal_holds(tenant_id,scope,reason) VALUES($1,'tenant','litígio em andamento')`, tenant)
	for _, on := range []bool{false, true} {
		if got := eligible(on); len(got) != 0 {
			t.Fatalf("switch=%v: tenant-wide hold must protect all: %v", on, got)
		}
	}
}

// CP.07 (Codex round 1, HIGH): a hold created after the candidate list was read still protects the group's file (erase re-checks under the retention lock).
func TestGroupMediaPurgeSeesAHoldCreatedAfterTheCandidateList(t *testing.T) {
	e := newEnv(t)
	tenant, conn := e.tenant()
	g := e.group(tenant, conn, jid1, "Com retenção legal", true)
	m := e.groupMediaMessage(tenant, g, "/api/files/x.jpg", "image/jpeg")
	e.exec(`UPDATE wa_group_message_media SET status='clean', created_at = now() - interval '400 days' WHERE group_message_id=$1`, m)
	repo := NewGroupMediaRepository(e.app)
	cutoff := time.Now().Add(-60 * 24 * time.Hour)
	cands, err := repo.ExpiredFiles(e.ctx, cutoff, 100)
	if err != nil || len(cands) != 1 {
		t.Fatalf("want one candidate, got %d err=%v", len(cands), err)
	}
	e.exec(`INSERT INTO retention_legal_holds(tenant_id,scope,reason) VALUES($1,'tenant','litígio em andamento')`, tenant)
	removed := false
	purged, err := repo.PurgeFile(e.ctx, cands[0], cutoff, func() error { removed = true; return nil })
	if err != nil || purged || removed {
		t.Fatalf("the hold must stop the erase: purged=%v removed=%v err=%v", purged, removed, err)
	}
}

// Group audios have no transcript today: the file is the only record of what was said, so it waits 180 days (migration 250) while images keep the 60.
func TestGroupAudioIsKeptLongerThanTheOtherFiles(t *testing.T) {
	e := newEnv(t)
	tenant, conn := e.tenant()
	g := e.group(tenant, conn, jid1, "Suporte", true)
	mk := func(kind string, ageDays int) uuid.UUID {
		m := e.groupMediaMessage(tenant, g, "/api/files/"+uuid.NewString(), "image/jpeg")
		e.exec(`UPDATE wa_group_message_media SET status='clean', kind=$3, created_at = now() - make_interval(days => $2) WHERE group_message_id=$1`, m, ageDays, kind)
		return m
	}
	image, audio, oldAudio := mk("image", 130), mk("audio", 130), mk("audio", 200)
	repo := NewGroupMediaRepository(e.app)
	cutoff := time.Now().Add(-60 * 24 * time.Hour)
	cands, err := repo.ExpiredFiles(e.ctx, cutoff, 100)
	if err != nil {
		t.Fatal(err)
	}
	got := map[uuid.UUID]bool{}
	for _, w := range cands {
		if w.TenantID == tenant {
			got[w.MessageID] = true
			if purged, err := repo.PurgeFile(e.ctx, w, cutoff, func() error { return nil }); err != nil || !purged {
				t.Fatalf("the erase must agree with the list: purged=%v err=%v", purged, err)
			}
		}
	}
	if !got[image] || got[audio] || !got[oldAudio] {
		t.Fatalf("eligible: image=%v audio 130d=%v audio 200d=%v, want true/false/true", got[image], got[audio], got[oldAudio])
	}
}
