package domain

import (
	"testing"

	"github.com/google/uuid"
)

func TestNewCommunityRequiresTenantAndName(t *testing.T) {
	user := uuid.New()
	if _, err := NewCommunity(uuid.Nil, "x", TypeDirect, user); err == nil {
		t.Fatal("expected error for nil tenant")
	}
	if _, err := NewCommunity(uuid.New(), "", TypeDirect, user); err == nil {
		t.Fatal("expected error for empty name")
	}
	if _, err := NewCommunity(uuid.New(), "Eletrochip", OperationalType("bogus"), user); err == nil {
		t.Fatal("expected error for invalid operational type")
	}
	c, err := NewCommunity(uuid.New(), "Eletrochip", TypeOutsourcedISP, user)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if c.Status != CommunityActive {
		t.Fatalf("new community must start active, got %s", c.Status)
	}
}

func TestNewCommunityDefaultsToUnclassified(t *testing.T) {
	c, err := NewCommunity(uuid.New(), "Grupo sem categoria", "", uuid.New())
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if c.OperationalType != TypeUnclassified {
		t.Fatalf("expected default unclassified, got %s", c.OperationalType)
	}
}

func TestItemLinkRequiresExactlyOneTarget(t *testing.T) {
	tenant, community, user := uuid.New(), uuid.New(), uuid.New()
	if _, err := newItemLink(tenant, community, nil, nil, ClassificationPrimary, OriginManual, user); err == nil {
		t.Fatal("expected error when neither group nor conversation is set")
	}
	groupID, conversationID := uuid.New(), uuid.New()
	if _, err := newItemLink(tenant, community, &groupID, &conversationID, ClassificationPrimary, OriginManual, user); err == nil {
		t.Fatal("expected error when both group and conversation are set")
	}
	link, err := NewGroupLink(tenant, community, groupID, ClassificationPrimary, OriginManual, user)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if link.Status != LinkActive || link.Version != 1 {
		t.Fatalf("new link must start active at version 1, got status=%s version=%d", link.Status, link.Version)
	}
}

func TestItemLinkRejectsInvalidOrigin(t *testing.T) {
	tenant, community, groupID, user := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	if _, err := NewGroupLink(tenant, community, groupID, ClassificationPrimary, LinkOrigin("hacked"), user); err == nil {
		t.Fatal("expected error for invalid origin")
	}
}
