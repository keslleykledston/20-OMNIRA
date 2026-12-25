package application

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/omnira/omnira/internal/tool/connectors"
)

func TestERPCursorRoundTripAndRefusal(t *testing.T) {
	for _, n := range []int{0, 1, 7, 100} {
		got, err := parseCursor(makeCursor('p', n), 'p')
		if err != nil || got != n {
			t.Errorf("cursor %d -> %d, %v", n, got, err)
		}
	}
	if n, err := parseCursor("", 'p'); err != nil || n != 0 {
		t.Errorf("empty cursor = %d, %v", n, err)
	}
	// a cursor of the other scope kind, garbage, a negative number and a huge one are refused
	for _, bad := range []string{makeCursor('o', 3), "!!", "cA", makeCursor('p', 1)[:2], "cC0x"} {
		if _, err := parseCursor(bad, 'p'); err == nil {
			t.Errorf("cursor %q should be refused", bad)
		}
	}
}

func TestERPPayloadHashBindsEverythingThePersonSaw(t *testing.T) {
	m1, m2, c := uuid.New(), uuid.New(), uuid.New()
	base := erpPayloadHash("req", c, []uuid.UUID{m1, m2})
	if base != erpPayloadHash("req", c, []uuid.UUID{m2, m1}) {
		t.Errorf("the selection is a set: another order is the same payload")
	}
	for name, other := range map[string]string{
		"another request (text, ticket, files)": erpPayloadHash("req2", c, []uuid.UUID{m1, m2}),
		"another demand":                        erpPayloadHash("req", uuid.New(), []uuid.UUID{m1, m2}),
		"a message dropped":                     erpPayloadHash("req", c, []uuid.UUID{m1}),
		"a message swapped":                     erpPayloadHash("req", c, []uuid.UUID{m1, uuid.New()}),
	} {
		if other == base {
			t.Errorf("%s must change the payload hash", name)
		}
	}
	if len(base) != 64 {
		t.Errorf("hash = %q", base)
	}
}

func TestERPTokenIsStoredOnlyAsAHash(t *testing.T) {
	h := tokenHashOf("erpc_secret")
	if len(h) != 64 || h == "erpc_secret" || h != tokenHashOf("erpc_secret") || h == tokenHashOf("erpc_secret2") {
		t.Errorf("token hash = %q", h)
	}
}

func TestERPListCacheIsShortBoundedAndPerKey(t *testing.T) {
	now := time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC)
	c := newERPListCache(20*time.Second, 2)
	page := &connectors.BrowsePage{Total: 1}
	c.put("a", page, now, now)
	if got, at, ok := c.get("a", now.Add(19*time.Second)); !ok || got != page || !at.Equal(now) {
		t.Errorf("inside the ttl: %v %v %v", got, at, ok)
	}
	if _, _, ok := c.get("b", now); ok {
		t.Errorf("another key (another tenant, company or kind of caller) must not hit")
	}
	if _, _, ok := c.get("a", now.Add(20*time.Second)); ok {
		t.Errorf("at the ttl the entry is gone")
	}
	c.put("x", page, now, now)
	c.put("y", page, now, now)
	c.put("z", page, now, now)
	if len(c.data) > 2 {
		t.Errorf("the cache grew past its bound: %d", len(c.data))
	}
	off := newERPListCache(0, 2)
	off.put("a", page, now, now)
	if _, _, ok := off.get("a", now); ok {
		t.Errorf("a zero ttl turns the cache off")
	}
}
