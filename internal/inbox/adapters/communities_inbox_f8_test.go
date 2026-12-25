package adapters_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	tenancyadapters "github.com/omnira/omnira/internal/tenancy/adapters"
	tenancyapplication "github.com/omnira/omnira/internal/tenancy/application"
)

// group-operations F8 (P09, G8): the communities in the groups view of the inbox, on a real PostgreSQL, through the same middleware the routes use.

type f8Env struct {
	*f3Env
}

func newF8Env(t *testing.T, clock time.Time) *f8Env {
	e := &f8Env{f3Env: newF3Env(t, clock)}
	authz := tenancyapplication.NewAuthorizationService(tenancyadapters.NewPostgresMembershipRepository(e.app), tenancyadapters.NewPostgresTenantRepository(e.app))
	session := tenancyadapters.AuthorizationMiddleware(e.app, authz)
	e.mux.Handle("GET /api/v1/tenants/{tenant_id}/inbox/communities/summary", session(http.HandlerFunc(e.h.CommunitiesSummary)))
	e.setEnv(true)
	return e
}

// setEnv is the instance switch OMNIRA_OPERATIONAL_COMMUNITIES_ENABLED (both handlers of the harness).
func (e *f8Env) setEnv(on bool) {
	e.lh.WithCommunities(on)
	e.h.WithCommunities(on)
}

func (e *f8Env) companyFlag(tenant uuid.UUID, on bool) {
	e.exec(`INSERT INTO tenant_entitlements(tenant_id,capability,enabled) VALUES($1,'group_communities_inbox',$2) ON CONFLICT (tenant_id,capability) DO UPDATE SET enabled=EXCLUDED.enabled`, tenant, on)
}

func (e *f8Env) community(tenant uuid.UUID, name string) uuid.UUID {
	id := uuid.New()
	e.exec(`INSERT INTO operational_communities(id,tenant_id,name) VALUES($1,$2,$3)`, id, tenant, name)
	return id
}

func (e *f8Env) link(tenant, community, group uuid.UUID, classification string) {
	e.exec(`INSERT INTO community_item_links(tenant_id,community_id,group_id,classification,origin) VALUES($1,$2,(SELECT wa_group_id FROM conversations WHERE id=$3),$4,'manual')`, tenant, community, group, classification)
}

// roleLike gives a member a tenant role copied from tenant_agent without the permissions matching `except` (SQL LIKE).
func (e *f8Env) roleLike(tenant uuid.UUID, except string) uuid.UUID {
	u, role := uuid.New(), uuid.New()
	e.exec(`INSERT INTO users(id,external_subject,email,status) VALUES($1,$2,$3,'active')`, u, u, u.String()+"@invalid")
	e.t.Cleanup(func() { _, _ = e.seed.Exec(e.ctx, `DELETE FROM users WHERE id=$1`, u) })
	e.exec(`INSERT INTO roles(id,tenant_id,key,name) VALUES($1,$2,$3,'sem')`, role, tenant, "f8-"+role.String())
	e.exec(`INSERT INTO role_permissions(role_id,permission_key) SELECT $1, rp.permission_key FROM role_permissions rp JOIN roles r ON r.id = rp.role_id
	        WHERE r.tenant_id IS NULL AND r.key = 'tenant_agent' AND rp.permission_key NOT LIKE $2`, role, except)
	e.exec(`INSERT INTO memberships(tenant_id,user_id,role_id,status) VALUES($1,$2,$3,'active')`, tenant, u, role)
	return u
}

type f8Row struct {
	ID          string `json:"id"`
	Communities []struct {
		ID             string `json:"id"`
		Name           string `json:"name"`
		Classification string `json:"classification"`
	} `json:"communities"`
	OpenReplyObligations *int `json:"open_reply_obligations"`
}

func (e *f8Env) groups(tenant, user uuid.UUID, query string) (int, []f8Row, string) {
	e.t.Helper()
	code, body := e.call(user, "GET", base(tenant)+"/conversations?view=group"+query, nil)
	var page struct {
		Items []f8Row `json:"items"`
		Next  string  `json:"next_cursor"`
	}
	if code == 200 {
		if err := json.Unmarshal(body, &page); err != nil {
			e.t.Fatal(err)
		}
	}
	return code, page.Items, page.Next
}

func f8Order(rows []f8Row) string {
	var s []string
	for _, r := range rows {
		s = append(s, r.ID)
	}
	return strings.Join(s, ",")
}

func f8Want(ids ...uuid.UUID) string {
	var s []string
	for _, id := range ids {
		s = append(s, id.String())
	}
	return strings.Join(s, ",")
}

type f8Summary struct {
	Unit                      string `json:"unit"`
	TotalGroups               int    `json:"total_groups"`
	TotalUnreadGroups         int    `json:"total_unread_groups"`
	TotalOpenObligationGroups int    `json:"total_open_obligation_groups"`
	MoreThanOne               int    `json:"groups_in_more_than_one_community"`
	Communities               []struct {
		ID             string  `json:"community_id"`
		Name           string  `json:"name"`
		Groups         int     `json:"groups"`
		Unread         int     `json:"unread_groups"`
		Obligations    int     `json:"open_obligation_groups"`
		LastActivityAt *string `json:"last_activity_at"`
	} `json:"communities"`
	Without struct {
		Groups         int     `json:"groups"`
		Unread         int     `json:"unread_groups"`
		Obligations    int     `json:"open_obligation_groups"`
		LastActivityAt *string `json:"last_activity_at"`
	} `json:"without_community"`
}

func (e *f8Env) summary(tenant, user uuid.UUID) (int, f8Summary) {
	e.t.Helper()
	code, body := e.call(user, "GET", base(tenant)+"/communities/summary", nil)
	var s f8Summary
	if code == 200 {
		if err := json.Unmarshal(body, &s); err != nil {
			e.t.Fatalf("%s: %v", body, err)
		}
	}
	return code, s
}

func (s f8Summary) line(id uuid.UUID) (g, unread, obl int) {
	for _, c := range s.Communities {
		if c.ID == id.String() {
			return c.Groups, c.Unread, c.Obligations
		}
	}
	return -1, -1, -1
}

// G8 + scenario 6: every group of the scope is reachable in the flat view, the optional collections order by the last valid message inside them, the totals never count a group
// twice, a group without community is always findable, and nothing of this widens access.
func TestF8_CommunitiesInTheGroupsView(t *testing.T) {
	now := time.Date(2026, 6, 11, 12, 0, 0, 0, time.UTC)
	e := newF8Env(t, now)
	tenant, other := e.tenant(), e.tenant()
	admin, agent := e.member(tenant, "tenant_admin"), e.member(tenant, "tenant_agent")
	noComm := e.roleLike(tenant, "community.%") // has group.read, lacks community.read
	noGroup := e.roleLike(tenant, "group.%")    // has community.read, lacks group.read
	e.flags(tenant, "inbox_group_views", "group_reply_obligations")
	e.companyFlag(tenant, true)
	conn := e.connection(tenant)
	ago := func(h int) time.Time { return now.Add(-time.Duration(h) * time.Hour) }

	g1, g2, g3, g4, g5 := e.group(tenant, conn.ID, "G1"), e.group(tenant, conn.ID, "G2"), e.group(tenant, conn.ID, "G3"), e.group(tenant, conn.ID, "G4"), e.group(tenant, conn.ID, "G5")
	m1 := e.msg(tenant, g1, "inbound", "text", ago(5))
	m2 := e.msg(tenant, g2, "inbound", "text", ago(4))
	e.msg(tenant, g3, "inbound", "text", ago(3))
	e.msg(tenant, g4, "inbound", "text", ago(2))
	e.msg(tenant, g5, "inbound", "text", ago(1))
	e.exec(`INSERT INTO messages(tenant_id,conversation_id,direction,message_type,body,status,private,sent_by_user_id,created_at) VALUES($1,$2,'outbound','text','nota','noted',true,$3,$4)`, tenant, g1, admin, ago(0)) // a private note never reorders
	c1, c2 := e.community(tenant, "ISP Norte"), e.community(tenant, "Clientes")
	e.link(tenant, c1, g1, "primary")
	e.link(tenant, c1, g2, "primary")
	e.link(tenant, c2, g2, "secondary") // G2 is in TWO communities
	e.link(tenant, c2, g3, "primary")
	// G4 and G5 are in no community. A community of ANOTHER company exists and is linked to its own group.
	connB := e.connection(other)
	gB := e.group(other, connB.ID, "GB")
	e.msg(other, gB, "inbound", "text", ago(1))
	cB := e.community(other, "Comunidade B")
	e.link(other, cB, gB, "primary")

	t.Run("flat view is untouched and lists every group", func(t *testing.T) {
		code, rows, _ := e.groups(tenant, admin, "")
		if code != 200 || len(rows) != 5 {
			t.Fatalf("flat = %d %v", code, f8Order(rows))
		}
		if f8Order(rows) != f8Want(g5, g4, g3, g2, g1) {
			t.Fatalf("flat order = %v, want chronological by the last valid message (the private note on G1 does not count)", f8Order(rows))
		}
		for _, r := range rows {
			if len(r.Communities) != 0 {
				t.Fatalf("a flat row carries communities: %+v", r)
			}
			if r.OpenReplyObligations == nil || *r.OpenReplyObligations != 0 {
				t.Fatalf("open_reply_obligations with the switch on = %v, want 0", r.OpenReplyObligations)
			}
		}
	})

	t.Run("by community, inside a community and unclassified", func(t *testing.T) {
		_, rows, _ := e.groups(tenant, admin, "&group_by=community")
		if f8Order(rows) != f8Want(g5, g4, g3, g2, g1) {
			t.Fatalf("group_by keeps the order: %v", f8Order(rows))
		}
		for _, r := range rows {
			if r.ID == g2.String() && len(r.Communities) != 2 {
				t.Fatalf("G2 should carry 2 communities: %+v", r)
			}
			if r.ID == g4.String() && len(r.Communities) != 0 {
				t.Fatalf("G4 has none: %+v", r)
			}
		}
		for query, wantOrder := range map[string]string{
			"&community_id=" + c1.String(): f8Want(g2, g1),
			"&community_id=" + c2.String(): f8Want(g3, g2), // G2 appears in each of its communities
			"&community_id=none":           f8Want(g5, g4), // the unclassified ones are always findable
		} {
			if code, rows, _ := e.groups(tenant, admin, query); code != 200 || f8Order(rows) != wantOrder {
				t.Fatalf("%s = %d %v, want %v", query, code, f8Order(rows), wantOrder)
			}
		}
		// the same cursor works inside a community (order by last valid message DESC, id DESC)
		code, p1, next := e.groups(tenant, admin, "&community_id="+c2.String()+"&limit=1")
		if code != 200 || f8Order(p1) != f8Want(g3) || next == "" {
			t.Fatalf("page 1 = %d %v next=%q", code, f8Order(p1), next)
		}
		if _, p2, _ := e.groups(tenant, admin, "&community_id="+c2.String()+"&limit=1&cursor="+next); f8Order(p2) != f8Want(g2) {
			t.Fatalf("page 2 = %v", f8Order(p2))
		}
		if code, _, _ := e.groups(tenant, admin, "&community_id=not-a-uuid"); code != 400 {
			t.Fatalf("bad community_id = %d", code)
		}
		if code, _, _ := e.groups(tenant, admin, "&group_by=whatever"); code != 400 {
			t.Fatalf("bad group_by = %d", code)
		}
		// archiving a community puts its groups back among the unclassified ones (nothing disappears)
		e.exec(`UPDATE operational_communities SET status='archived', archived_at=now() WHERE id=$1`, c2)
		if _, rows, _ := e.groups(tenant, admin, "&community_id=none"); f8Order(rows) != f8Want(g5, g4, g3) {
			t.Fatalf("after archiving C2, none = %v", f8Order(rows))
		}
		e.exec(`UPDATE operational_communities SET status='active', archived_at=NULL WHERE id=$1`, c2)
	})

	t.Run("summary counts distinct groups, never twice", func(t *testing.T) {
		code, s := e.summary(tenant, admin)
		if code != 200 || s.Unit != "distinct_group_conversations" {
			t.Fatalf("summary = %d %+v", code, s)
		}
		g1n, _, _ := s.line(c1)
		g2n, _, _ := s.line(c2)
		sum := g1n + g2n + s.Without.Groups
		if s.TotalGroups != 5 || g1n != 2 || g2n != 2 || s.Without.Groups != 2 || sum != 6 || s.MoreThanOne != 1 {
			t.Fatalf("total=%d C1=%d C2=%d none=%d (sum of lines %d) overlap=%d; want total 5 with lines 2+2+2=6 and 1 group in more than one", s.TotalGroups, g1n, g2n, s.Without.Groups, sum, s.MoreThanOne)
		}
		if s.TotalUnreadGroups != 5 || s.Without.Unread != 2 {
			t.Fatalf("every group has an unread message for the admin: total %d without %d", s.TotalUnreadGroups, s.Without.Unread)
		}
		if _, u1, _ := s.line(c1); u1 != 2 {
			t.Fatalf("C1 unread groups = %d", u1)
		}
		// G2 is read by the admin: -1 in BOTH of its communities, but only -1 in the total
		if code, _ := e.markRead(tenant, admin, g2, m2); code != 200 {
			t.Fatal("mark read")
		}
		_, s = e.summary(tenant, admin)
		_, u1, _ := s.line(c1)
		_, u2, _ := s.line(c2)
		if u1 != 1 || u2 != 1 || s.TotalUnreadGroups != 4 {
			t.Fatalf("after reading G2: C1 %d C2 %d total %d, want 1, 1 and 4", u1, u2, s.TotalUnreadGroups)
		}
		// the unread is the CALLER's: the agent still has all five
		if _, sa := e.summary(tenant, agent); sa.TotalUnreadGroups != 5 {
			t.Fatalf("the agent's own unread = %d, want 5", sa.TotalUnreadGroups)
		}
		// an open obligation on G2 counts once in the total and once in each of its communities
		if code, o := e.createObl(tenant, admin, g2, m2, nil); code != 201 || o.Status != "open" {
			t.Fatalf("obligation = %d", code)
		}
		_ = m1
		_, s = e.summary(tenant, admin)
		_, _, o1 := s.line(c1)
		_, _, o2 := s.line(c2)
		if o1 != 1 || o2 != 1 || s.TotalOpenObligationGroups != 1 || s.Without.Obligations != 0 {
			t.Fatalf("obligations C1 %d C2 %d total %d", o1, o2, s.TotalOpenObligationGroups)
		}
		// per-row open_reply_obligations (B2) on the same data
		_, rows, _ := e.groups(tenant, admin, "")
		for _, r := range rows {
			wantN := 0
			if r.ID == g2.String() {
				wantN = 1
			}
			if r.OpenReplyObligations == nil || *r.OpenReplyObligations != wantN {
				t.Fatalf("row %s open_reply_obligations = %v, want %d", r.ID, r.OpenReplyObligations, wantN)
			}
		}
		// last activity of the unclassified line = the last valid message of G5
		if s.Without.LastActivityAt == nil || !strings.HasPrefix(*s.Without.LastActivityAt, "2026-06-11T11:00:00") {
			t.Fatalf("without-community last activity = %v", s.Without.LastActivityAt)
		}
	})

	t.Run("company B is a different world", func(t *testing.T) {
		// B's community id, known to the caller of A: 404 on the list (never a leak of a name or of a count)
		if code, _, _ := e.groups(tenant, admin, "&community_id="+cB.String()); code != 404 {
			t.Fatalf("another company's community = %d, want 404", code)
		}
		// and the summary of A never carries B's community or group
		_, s := e.summary(tenant, admin)
		for _, c := range s.Communities {
			if c.ID == cB.String() {
				t.Fatal("B's community in A's summary")
			}
		}
		// a member of A asking the route of B: refused by the tenant session
		if code, _ := e.summary(other, admin); code == 200 {
			t.Fatal("A's admin read B's summary")
		}
		if code, _, _ := e.groups(other, admin, "&community_id="+cB.String()); code == 200 {
			t.Fatal("A's admin listed B's groups")
		}
	})

	t.Run("who cannot use it keeps the flat view", func(t *testing.T) {
		// without community.read: parameters ignored (flat list, all five), summary 403
		code, rows, _ := e.groups(tenant, noComm, "&community_id="+c1.String()+"&group_by=community")
		if code != 200 || len(rows) != 5 || len(rows[0].Communities) != 0 {
			t.Fatalf("no community.read: %d rows=%d", code, len(rows))
		}
		if code, _ := e.summary(tenant, noComm); code != 403 {
			t.Fatalf("summary without community.read = %d, want 403", code)
		}
		// without group.read: the groups are not readable (RLS), so neither is any count of them
		code, rows, _ = e.groups(tenant, noGroup, "&community_id="+c1.String())
		if code != 200 || len(rows) != 0 {
			t.Fatalf("no group.read: %d rows=%d, want 0", code, len(rows))
		}
		if code, s := e.summary(tenant, noGroup); code == 200 && s.TotalGroups != 0 {
			t.Fatalf("no group.read summary counts %d groups", s.TotalGroups)
		}
	})

	t.Run("switches", func(t *testing.T) {
		e.companyFlag(tenant, false)
		code, rows, _ := e.groups(tenant, admin, "&community_id="+c1.String()+"&group_by=community")
		if code != 200 || len(rows) != 5 || len(rows[0].Communities) != 0 {
			t.Fatalf("company switch off: %d rows=%d (parameters must be ignored)", code, len(rows))
		}
		if code, _ := e.summary(tenant, admin); code != 403 {
			t.Fatalf("summary with the company switch off = %d", code)
		}
		e.companyFlag(tenant, true)
		e.setEnv(false)
		code, rows, _ = e.groups(tenant, admin, "&community_id=none")
		if code != 200 || len(rows) != 5 {
			t.Fatalf("env switch off: %d rows=%d", code, len(rows))
		}
		if code, _ := e.summary(tenant, admin); code != 403 {
			t.Fatalf("summary with the env switch off = %d", code)
		}
		e.setEnv(true)
		// the views switch off: view is ignored altogether and so are the parameters
		e.flags(tenant)
		if code, _ := e.summary(tenant, admin); code != 403 {
			t.Fatalf("summary without inbox_group_views = %d", code)
		}
		e.flags(tenant, "inbox_group_views", "group_reply_obligations")
	})

	t.Run("revoked membership", func(t *testing.T) {
		e.exec(`UPDATE memberships SET status='revoked' WHERE tenant_id=$1 AND user_id=$2`, tenant, agent)
		if code, _ := e.summary(tenant, agent); code == 200 {
			t.Fatal("a revoked member read the summary")
		}
		if code, _, _ := e.groups(tenant, agent, "&community_id="+c1.String()); code == 200 {
			t.Fatal("a revoked member listed groups")
		}
	})
}
