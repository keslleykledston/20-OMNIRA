package adapters_test

import (
	"context"
	"encoding/json"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/nats-io/nats.go"
	inboxadapters "github.com/omnira/omnira/internal/inbox/adapters"
)

// GROUPCONV.2 (ADR-0061): an event of a WhatsApp group's conversation (marked "group" by the realtime bridge from the database) reaches only a
// person who may read groups, on the instance stream and on a conversation stream, and stops the moment that right is lost. Unknown = withheld.

type groupAuth struct {
	*fakeAuth
	readable atomic.Bool
	failing  atomic.Bool
}

func (g *groupAuth) GroupsReadable(context.Context, uuid.UUID, uuid.UUID) (bool, error) {
	if g.failing.Load() {
		return false, context.DeadlineExceeded
	}
	return g.readable.Load(), nil
}

var _ inboxadapters.GroupStreamAuthorizer = (*groupAuth)(nil)

func groupFixture(t *testing.T, readable bool) (*sseFixture, *groupAuth) {
	t.Helper()
	var ga *groupAuth
	f := newSSEAuthWith(t, inboxadapters.RealtimeOptions{Recheck: 100 * time.Millisecond, Keepalive: 80 * time.Millisecond}, func(base *fakeAuth) inboxadapters.StreamAuthorizer {
		ga = &groupAuth{fakeAuth: base}
		ga.readable.Store(readable)
		return ga
	})
	return f, ga
}

func publishKind(t *testing.T, nc *nats.Conn, tenant, conv uuid.UUID, group bool) {
	t.Helper()
	ev := map[string]any{"type": "message_received", "id": conv.String(), "timestamp": time.Now().UTC().Format(time.RFC3339Nano), "data": map[string]any{"message_id": "m"}}
	if group {
		ev["group"] = true
	}
	body, _ := json.Marshal(ev)
	if err := nc.Publish("inbox.events."+tenant.String()+"."+conv.String(), body); err != nil {
		t.Fatal(err)
	}
	_ = nc.Flush()
}

func TestSSEGroupEventsReachOnlyWhoMayReadGroups(t *testing.T) {
	groupConv := uuid.New()

	t.Run("a person who may read groups gets them", func(t *testing.T) {
		f, _ := groupFixture(t, true)
		_, r, _ := f.open(t, "/t/"+f.tenant.String()+"/events")
		time.Sleep(150 * time.Millisecond)
		publishKind(t, f.nc, f.tenant, groupConv, true)
		data, err := nextData(r)
		if err != nil || !strings.Contains(data, groupConv.String()) || !strings.Contains(data, `"group":true`) {
			t.Fatalf("group event not delivered: %s %v", data, err)
		}
	})

	t.Run("a person who may not never hears of a group conversation", func(t *testing.T) {
		f, _ := groupFixture(t, false)
		_, r, _ := f.open(t, "/t/"+f.tenant.String()+"/events")
		time.Sleep(150 * time.Millisecond)
		publishKind(t, f.nc, f.tenant, groupConv, true)
		publishKind(t, f.nc, f.tenant, f.conv, false)
		data, err := nextData(r)
		if err != nil || strings.Contains(data, groupConv.String()) || !strings.Contains(data, f.conv.String()) {
			t.Fatalf("leak or missing ordinary event: %s %v", data, err)
		}
	})

	t.Run("without the group face (older authorizer) group events are withheld", func(t *testing.T) {
		f := newSSE(t, time.Hour)
		_, r, _ := f.open(t, "/t/"+f.tenant.String()+"/events")
		time.Sleep(150 * time.Millisecond)
		publishKind(t, f.nc, f.tenant, groupConv, true)
		publishKind(t, f.nc, f.tenant, f.conv, false)
		data, err := nextData(r)
		if err != nil || strings.Contains(data, groupConv.String()) {
			t.Fatalf("fail-open: %s %v", data, err)
		}
	})

	t.Run("an error answering is a no", func(t *testing.T) {
		f, ga := groupFixture(t, true)
		ga.failing.Store(true)
		_, r, _ := f.open(t, "/t/"+f.tenant.String()+"/events")
		time.Sleep(150 * time.Millisecond)
		publishKind(t, f.nc, f.tenant, groupConv, true)
		publishKind(t, f.nc, f.tenant, f.conv, false)
		data, err := nextData(r)
		if err != nil || strings.Contains(data, groupConv.String()) {
			t.Fatalf("fail-open on error: %s %v", data, err)
		}
	})

	t.Run("losing group.read stops group events at the next recheck, on a conversation stream too", func(t *testing.T) {
		f, ga := groupFixture(t, true)
		_, r, _ := f.open(t, "/t/"+f.tenant.String()+"/c/"+groupConv.String()+"/events")
		time.Sleep(150 * time.Millisecond)
		publishKind(t, f.nc, f.tenant, groupConv, true)
		if data, err := nextData(r); err != nil || !strings.Contains(data, groupConv.String()) {
			t.Fatalf("before revocation: %s %v", data, err)
		}
		ga.readable.Store(false)
		time.Sleep(300 * time.Millisecond) // past a recheck
		publishKind(t, f.nc, f.tenant, groupConv, true)
		got := make(chan string, 1)
		go func() {
			d, _ := nextData(r)
			got <- d
		}()
		select {
		case d := <-got:
			if strings.Contains(d, groupConv.String()) {
				t.Fatalf("group event after revocation: %s", d)
			}
		case <-time.After(500 * time.Millisecond):
		}
	})
}

// ADR-0061 "Agentes": group.read is not a pass to every group. An agent who may read groups and whom the sector scope restricts hears of a group
// conversation only when it is in their reach, exactly like a private one: the group check and the sector filter both apply, through the same
// ConversationVisible decision.
type groupSectorAuth struct {
	*fakeAuth
}

func (groupSectorAuth) GroupsReadable(context.Context, uuid.UUID, uuid.UUID) (bool, error) {
	return true, nil
}
func (groupSectorAuth) SectorRestricted(context.Context, uuid.UUID, uuid.UUID) (bool, error) {
	return true, nil
}

func TestSSEGroupEventsFollowTheSectorScopeLikePrivateOnes(t *testing.T) {
	inReach, outOfReach, privateOut := uuid.New(), uuid.New(), uuid.New()
	f := newSSEAuthWith(t, inboxadapters.RealtimeOptions{Recheck: 100 * time.Millisecond, Keepalive: 80 * time.Millisecond, VisibilityTTL: time.Millisecond},
		func(base *fakeAuth) inboxadapters.StreamAuthorizer {
			base.hidden[outOfReach] = true // a group conversation of a queue the agent is not in
			base.hidden[privateOut] = true // a private conversation of that same queue
			return groupSectorAuth{fakeAuth: base}
		})
	_, r, _ := f.open(t, "/t/"+f.tenant.String()+"/events")
	time.Sleep(150 * time.Millisecond)
	publishKind(t, f.nc, f.tenant, outOfReach, true)
	publishKind(t, f.nc, f.tenant, privateOut, false)
	publishKind(t, f.nc, f.tenant, inReach, true)
	data, err := nextData(r)
	if err != nil || strings.Contains(data, outOfReach.String()) || strings.Contains(data, privateOut.String()) || !strings.Contains(data, inReach.String()) {
		t.Fatalf("a restricted agent with group.read: want only the group conversation in reach, got %q %v", data, err)
	}
}
