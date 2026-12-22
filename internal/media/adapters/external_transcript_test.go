package adapters

import (
	"fmt"
	"math/rand"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/omnira/omnira/internal/media/ports"
)

func (e *menv) audioOptIn(tenant uuid.UUID) {
	e.optIn(tenant, true, "key-do-tenant-1234567890")
	e.exec(`UPDATE tenant_ai_integrations SET audio_enabled=true, audio_consent_version='v1', audio_consent_at=now() WHERE tenant_id=$1`, tenant)
}

func (e *menv) groupConversation(tenant uuid.UUID, reading string) uuid.UUID {
	channel, group, conv := uuid.New(), uuid.New(), uuid.New()
	e.exec(`INSERT INTO channel_connections(id,tenant_id,channel,provider,provider_kind,external_number_id,status,capabilities)
	        VALUES($1,$2,'whatsapp','waha','unofficial',$3,'active','{}')`, channel, tenant, channel.String())
	e.exec(`INSERT INTO wa_groups(id,tenant_id,channel_connection_id,provider_group_id,name,enabled,reading_state) VALUES($1,$2,$3,$4,'Grupo',$5='enabled',$5)`, group, tenant, channel, fmt.Sprintf("1203%014d@g.us", rand.Int63n(1e14)), reading)
	e.exec(`INSERT INTO conversations(id,tenant_id,wa_group_id,channel_connection_id,conversation_kind,title,status) VALUES($1,$2,$3,$4,'group','Grupo','open')`, conv, tenant, group, channel)
	return conv
}

// Each audio belongs to exactly one engine, and the external one only ever gets what the organization accepted to send.
func TestEachAudioHasOneEngineAndOnlyAcceptedAudioGoesOut(t *testing.T) {
	e := newMEnv(t)
	repo := NewPostgresRepository(e.app)
	a, convA := e.tenant()
	images, convImages := e.tenant() // the integration is on, audio was never accepted
	none, convNone := e.tenant()
	suspended, convSuspended := e.tenant()
	e.audioOptIn(a)
	e.optIn(images, true, "key-do-tenant-1234567890")
	e.audioOptIn(suspended)

	out := e.cleanMedia(a, convA, "audio/ogg", "audio")
	old := e.cleanMedia(a, convA, "audio/ogg", "audio")
	e.exec(`UPDATE message_media SET created_at = now() - interval '8 days' WHERE message_id=$1`, old)
	group := e.cleanMedia(a, e.groupConversation(a, "enabled"), "audio/ogg", "audio")
	excluded := e.cleanMedia(a, e.groupConversation(a, "excluded"), "audio/ogg", "audio")
	imagesOnly := e.cleanMedia(images, convImages, "audio/ogg", "audio")
	other := e.cleanMedia(none, convNone, "audio/ogg", "audio")
	stopped := e.cleanMedia(suspended, convSuspended, "audio/ogg", "audio")
	e.exec(`UPDATE tenants SET status='suspended' WHERE id=$1`, suspended)

	claim := func(external bool) (ids []uuid.UUID) {
		t.Helper()
		e.exec(`UPDATE message_media_analysis SET status='pending', attempts=0, next_attempt_at=now() WHERE tenant_id = ANY($1)`, []uuid.UUID{a, images, none, suspended})
		var items []ports.AnalysisWork
		var err error
		if external {
			items, err = repo.ClaimExternalTranscripts(e.ctx, 1000, time.Minute)
		} else {
			items, err = repo.ClaimAnalysis(e.ctx, "transcript", 1000, time.Minute)
		}
		if err != nil {
			t.Fatal(err)
		}
		for _, it := range items {
			ids = append(ids, it.MessageID)
		}
		return ids
	}
	check := func(step string, external, local []uuid.UUID) {
		t.Helper()
		ext, loc := claim(true), claim(false)
		for name, m := range map[string]uuid.UUID{"accepted": out, "old": old, "group": group, "excluded group": excluded, "images only": imagesOnly, "other tenant": other, "suspended": stopped} {
			if slices.Contains(ext, m) != slices.Contains(external, m) {
				t.Errorf("%s: %s in the external queue = %v", step, name, slices.Contains(ext, m))
			}
			if slices.Contains(loc, m) != slices.Contains(local, m) {
				t.Errorf("%s: %s in the local queue = %v", step, name, slices.Contains(loc, m))
			}
		}
	}
	check("audio only", []uuid.UUID{out}, []uuid.UUID{old, group, excluded, imagesOnly, other})
	// group audio needs the group consent too, and an enabled group
	e.exec(`UPDATE tenant_ai_integrations SET group_media_enabled=true WHERE tenant_id=$1`, a)
	check("with groups", []uuid.UUID{out, group}, []uuid.UUID{old, excluded, imagesOnly, other})
	// switched off: everything is local again
	e.exec(`UPDATE tenant_ai_integrations SET audio_enabled=false WHERE tenant_id=$1`, a)
	check("switched off", nil, []uuid.UUID{out, old, group, excluded, imagesOnly, other})

	var engine string
	_ = e.seed.QueryRow(e.ctx, `SELECT engine FROM message_media_analysis WHERE message_id=$1`, out).Scan(&engine)
	if engine != "whisper-local" {
		t.Errorf("engine = %q after the local claim", engine)
	}
	e.exec(`UPDATE tenant_ai_integrations SET audio_enabled=true WHERE tenant_id=$1`, a)
	claim(true)
	_ = e.seed.QueryRow(e.ctx, `SELECT engine FROM message_media_analysis WHERE message_id=$1`, out).Scan(&engine)
	if engine != "gemini" {
		t.Errorf("engine = %q after the external claim", engine)
	}
}

func TestResolverTellsWhetherAudioWasAccepted(t *testing.T) {
	e := newMEnv(t)
	a, _ := e.tenant()
	b, _ := e.tenant()
	e.audioOptIn(a)
	e.optIn(b, true, "key-do-tenant-1234567890")
	r := NewTenantAIResolver(e.app, xorCipher{})
	if got, err := r.Resolve(e.ctx, a); err != nil || got == nil || !got.AudioEnabled {
		t.Errorf("accepted: %+v %v", got, err)
	}
	if got, err := r.Resolve(e.ctx, b); err != nil || got == nil || got.AudioEnabled {
		t.Errorf("images only: %+v %v", got, err)
	}
}
