package adapters

import (
	"context"
	"net/http"
	"testing"

	"github.com/google/uuid"

	communitiesapp "github.com/omnira/omnira/internal/communities/application"
)

// fakeClassifier never calls a real model — it always picks the FIRST community it is offered (or none,
// if told to), proving GenerateSuggestions' plumbing (candidate selection, insertion, idempotent
// skip-if-pending) without any network dependency.
type fakeClassifier struct {
	pick bool
}

func (f fakeClassifier) Suggest(_ context.Context, _ uuid.UUID, _ communitiesapp.GroupSignal, communities []communitiesapp.CommunityOption) (*communitiesapp.Suggestion, error) {
	if !f.pick || len(communities) == 0 {
		return &communitiesapp.Suggestion{Confidence: 0.1, Evidence: "sem correspondência clara", Reason: "nenhuma comunidade parecida"}, nil
	}
	id := communities[0].ID
	return &communitiesapp.Suggestion{CommunityID: &id, Confidence: 0.87, Evidence: "nome do grupo contém o nome da comunidade", Reason: "correspondência direta de nome"}, nil
}

func TestGenerateSuggestions_RequiresClassifierConfigured(t *testing.T) {
	e := newEnv(t)
	tenant := e.tenant()
	admin := e.member(tenant, "tenant_admin", "active")

	rec := call(t, e.app, tenant, admin, "POST", "/x", nil, nil, e.h.GenerateSuggestions)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("without a classifier wired, expected 503, got status=%d body=%s", rec.Code, rec.Body)
	}
}

func TestGenerateSuggestions_CreatesReviewableRowsAndSkipsClassifiedGroups(t *testing.T) {
	e := newEnv(t)
	tenant := e.tenant()
	admin := e.member(tenant, "tenant_admin", "active")
	conn := e.connection(tenant)
	unclassified := e.group(tenant, conn)
	alreadyClassified := e.group(tenant, conn)
	community := e.community(tenant, admin, "Eletrochip")
	call(t, e.app, tenant, admin, "POST", "/x", linkItemRequest{GroupID: strPtr(alreadyClassified.String()), Classification: "primary"},
		map[string]string{"community_id": community.String()}, e.h.LinkItem)

	h2 := NewHandler(e.app, nil).WithClassifier(fakeClassifier{pick: true})
	rec := call(t, e.app, tenant, admin, "POST", "/x", nil, nil, h2.GenerateSuggestions)
	if rec.Code != http.StatusOK {
		t.Fatalf("generate suggestions: status=%d body=%s", rec.Code, rec.Body)
	}
	result := decodeBody[generateSuggestionsResult](t, rec)
	if result.Generated != 1 {
		t.Fatalf("expected exactly 1 suggestion (only the unclassified group), got %+v", result)
	}

	rec = call(t, e.app, tenant, admin, "GET", "/x", nil, nil, e.h.ListSuggestions)
	list := decodeBody[[]suggestionItemView](t, rec)
	if len(list) != 1 || list[0].GroupID == nil || *list[0].GroupID != unclassified {
		t.Fatalf("unexpected suggestion list: %+v", list)
	}
	if list[0].SuggestedCommunityID == nil || *list[0].SuggestedCommunityID != community {
		t.Fatalf("expected the fake classifier's pick to be recorded, got %+v", list[0])
	}

	// Calling again must not duplicate the suggestion (live-pending unique index, migration 000209).
	rec = call(t, e.app, tenant, admin, "POST", "/x", nil, nil, h2.GenerateSuggestions)
	if result := decodeBody[generateSuggestionsResult](t, rec); result.Generated != 0 {
		t.Fatalf("second run should generate nothing new (a pending suggestion already exists), got %+v", result)
	}
}

func TestApproveSuggestion_CreatesLinkAndIsNotDoubleDecidable(t *testing.T) {
	e := newEnv(t)
	tenant := e.tenant()
	admin := e.member(tenant, "tenant_admin", "active")
	conn := e.connection(tenant)
	group := e.group(tenant, conn)
	community := e.community(tenant, admin, "Eletrochip")

	h2 := NewHandler(e.app, nil).WithClassifier(fakeClassifier{pick: true})
	call(t, e.app, tenant, admin, "POST", "/x", nil, nil, h2.GenerateSuggestions)
	rec := call(t, e.app, tenant, admin, "GET", "/x", nil, nil, e.h.ListSuggestions)
	suggestion := decodeBody[[]suggestionItemView](t, rec)[0]

	rec = call(t, e.app, tenant, admin, "POST", "/x", nil, map[string]string{"suggestion_id": suggestion.ID.String()}, e.h.ApproveSuggestion)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("approve: status=%d body=%s", rec.Code, rec.Body)
	}
	var linkedCommunity uuid.UUID
	var origin string
	if err := e.seed.QueryRow(e.ctx,
		`SELECT community_id, origin FROM community_item_links WHERE tenant_id=$1 AND group_id=$2 AND status='active'`,
		tenant, group).Scan(&linkedCommunity, &origin); err != nil {
		t.Fatal(err)
	}
	if linkedCommunity != community || origin != "ai_suggested_approved" {
		t.Fatalf("unexpected link after approval: community=%s origin=%s", linkedCommunity, origin)
	}

	// Approving (or rejecting) an already-decided suggestion is refused, not silently re-applied.
	rec = call(t, e.app, tenant, admin, "POST", "/x", nil, map[string]string{"suggestion_id": suggestion.ID.String()}, e.h.ApproveSuggestion)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("re-approving should 404, got status=%d body=%s", rec.Code, rec.Body)
	}
}

func TestRejectSuggestion_LeavesTheGroupUnclassified(t *testing.T) {
	e := newEnv(t)
	tenant := e.tenant()
	admin := e.member(tenant, "tenant_admin", "active")
	conn := e.connection(tenant)
	group := e.group(tenant, conn)
	e.community(tenant, admin, "Eletrochip")

	h2 := NewHandler(e.app, nil).WithClassifier(fakeClassifier{pick: true})
	call(t, e.app, tenant, admin, "POST", "/x", nil, nil, h2.GenerateSuggestions)
	rec := call(t, e.app, tenant, admin, "GET", "/x", nil, nil, e.h.ListSuggestions)
	suggestion := decodeBody[[]suggestionItemView](t, rec)[0]

	rec = call(t, e.app, tenant, admin, "POST", "/x", nil, map[string]string{"suggestion_id": suggestion.ID.String()}, e.h.RejectSuggestion)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("reject: status=%d body=%s", rec.Code, rec.Body)
	}
	var n int
	if err := e.seed.QueryRow(e.ctx, `SELECT count(*) FROM community_item_links WHERE tenant_id=$1 AND group_id=$2`, tenant, group).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatalf("rejecting a suggestion must never create a link, got %d", n)
	}
}
