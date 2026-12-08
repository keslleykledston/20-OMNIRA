package adapters_test

// ADR-0061 "Tarefas pelo Hub" (migration 000217) on a real PostgreSQL, through the REAL middleware and the service module's own routes: a Hub agent
// attending a company (delegated context: live grant + contract) concludes the company's internal tasks it can see, with service.close in the grant
// AND the contract's ceiling, inside the contract's queues, one instance at a time, and never becomes a member. Concluding a task never touches an
// external service order (ERP). The trail names the agent, the hub, the contract and the grant, under the company that owns the task.

import (
	"context"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"
	platformdb "github.com/omnira/omnira/internal/platform/db"
)

func TestHubDelegateConcludesTheTasksOfItsScopeAndNothingElse(t *testing.T) {
	s := newSvcWorld(t)
	agent := s.agentWith(serviceKeys...)
	member := s.user("tasks-member")
	s.directMember(member, "A")
	integ := uuid.New()
	s.exec(`INSERT INTO channel_connections(id, tenant_id, channel, provider, provider_kind, external_number_id) VALUES($1,$2,'erp','fake_erp','official',$3)`, integ, s.tenant["A"], "erp-"+integ.String())

	sess := s.call(agent, "A", true, "POST", "/service-sessions", fmt.Sprintf(`{"conversation_id":"%s"}`, s.conv["A"]))
	if sess.code != http.StatusCreated {
		t.Fatalf("open: %d %v", sess.code, sess.body)
	}
	sid := sess.body["id"].(string)
	task := s.call(agent, "A", true, "POST", "/service-tasks", fmt.Sprintf(`{"title":"Trocar o roteador","session_id":"%s"}`, sid))
	if task.code != http.StatusCreated {
		t.Fatalf("create: %d %v", task.code, task.body)
	}
	tid := task.body["id"].(string)
	// an external service order linked to the same task: concluding the internal task must leave it as it is
	s.gw.Put(snapshotOS("8101", time.Now().UTC().Add(-time.Hour)))
	if l := s.call(agent, "A", true, "POST", "/external-records", fmt.Sprintf(`{"integration_id":"%s","external_type":"service_order","external_id":"8101","task_id":"%s"}`, integ, tid)); l.code != http.StatusCreated {
		t.Fatalf("link an order to the task: %d %v", l.code, l.body)
	}
	recordBefore := s.ownerOne(`SELECT external_status || '|' || status_class || '|' || version FROM external_records WHERE tenant_id = $1 AND external_id = '8101'`, s.tenant["A"])
	createCalls := s.gw.CreateCalls

	// update and start (service.update): already worked before 000217
	if r := s.call(agent, "A", true, "PATCH", "/service-tasks/"+tid, `{"priority":"high"}`, "If-Match", `"1"`); r.code != http.StatusOK {
		t.Fatalf("update: %d %v", r.code, r.body)
	}
	if r := s.call(agent, "A", true, "POST", "/service-tasks/"+tid+"/start", ``, "If-Match", `"2"`); r.code != http.StatusOK {
		t.Fatalf("start: %d %v", r.code, r.body)
	}

	// the contract's ceiling without service.close: the grant claiming it changes nothing
	s.ceiling("A", "service.read", "service.create", "service.update", "service.assign", "service.link_external", "conversation.read")
	if r := s.call(agent, "A", true, "POST", "/service-tasks/"+tid+"/complete", ``, "If-Match", `"3"`); r.code != http.StatusForbidden {
		t.Fatalf("complete without service.close in the ceiling: %d %v", r.code, r.body)
	}
	s.ceiling("A", append([]string{"service.request_external", "tenant.manage", "contact.read"}, serviceKeys...)...)

	// in scope, with the key in both: concluded, signed by the agent
	done := s.call(agent, "A", true, "POST", "/service-tasks/"+tid+"/complete", ``, "If-Match", `"3"`)
	if done.code != http.StatusOK || done.body["status"] != "done" {
		t.Fatalf("a delegate concludes a task of its scope: %d %v", done.code, done.body)
	}
	if got := s.ownerOne(`SELECT completed_by_user_id::text FROM service_tasks WHERE id = $1`, tid); got != agent.String() {
		t.Fatalf("completed_by = %s, want the agent", got)
	}
	if n := s.count(`SELECT count(*) FROM memberships WHERE user_id = $1`, agent); n != 0 {
		t.Fatalf("the agent became a member: %d memberships", n)
	}
	// the audit trail: the company that owns the task, the agent, the hub, the contract and the grant
	var tenant, actor uuid.UUID
	var via, hubID, contract, grant, to string
	if err := s.owner.QueryRow(s.ctx, `SELECT tenant_id, actor_id, metadata->>'via', metadata->>'hub_id', metadata->>'contract_id', COALESCE(metadata->>'grant_id',''), metadata->>'to'
		FROM audit_events WHERE action = 'service_task.status_changed' AND resource_id = $1 AND metadata->>'to' = 'done'`, tid).
		Scan(&tenant, &actor, &via, &hubID, &contract, &grant, &to); err != nil {
		t.Fatalf("the completion is audited: %v", err)
	}
	if tenant != s.tenant["A"] || actor != agent || via != "hub" || hubID != s.hub.String() || contract != s.contract["A"].String() || grant == "" {
		t.Fatalf("audit: tenant %s actor %s via %s hub %s contract %s grant %q", tenant, actor, via, hubID, contract, grant)
	}
	if n := s.count(`SELECT count(*) FROM context_events WHERE tenant_id = $1 AND entity_id = $2 AND event_type = 'service_task.status_changed' AND actor_id = $3 AND actor_type = 'user'`, s.tenant["A"], tid, agent); n != 2 {
		t.Fatalf("history of the task signed by the agent (start + complete): %d", n)
	}
	// the internal task is not the external order: nothing asked of the ERP, the linked record unchanged, no request written
	if s.gw.CreateCalls != createCalls {
		t.Fatalf("concluding a task called the ERP: %d -> %d", createCalls, s.gw.CreateCalls)
	}
	if got := s.ownerOne(`SELECT external_status || '|' || status_class || '|' || version FROM external_records WHERE tenant_id = $1 AND external_id = '8101'`, s.tenant["A"]); got != recordBefore {
		t.Fatalf("the external order changed: %s -> %s", recordBefore, got)
	}
	if n := s.count(`SELECT count(*) FROM external_record_requests WHERE tenant_id = $1`, s.tenant["A"]); n != 0 {
		t.Fatalf("concluding a task wrote %d requests to the ERP", n)
	}
	// reopen (service.close) and conclude again
	if r := s.call(agent, "A", true, "POST", "/service-tasks/"+tid+"/reopen", `{"reason":"cliente voltou a reclamar"}`, "If-Match", `"4"`); r.code != http.StatusOK {
		t.Fatalf("reopen: %d %v", r.code, r.body)
	}

	// a task of another queue (the member's session on A2), and a task of a case the agent cannot see: not there
	other := s.call(member, "A", false, "POST", "/service-sessions", fmt.Sprintf(`{"conversation_id":"%s"}`, s.conv["A2"]))
	otherTask := s.call(member, "A", false, "POST", "/service-tasks", fmt.Sprintf(`{"title":"Outra fila","session_id":"%s"}`, other.body["id"]))
	otherCase := s.call(member, "A", false, "POST", "/service-cases", fmt.Sprintf(`{"title":"Outro caso","session_id":"%s"}`, other.body["id"]))
	caseTask := s.call(member, "A", false, "POST", "/service-tasks", fmt.Sprintf(`{"title":"Do outro caso","case_id":"%s"}`, otherCase.body["id"]))
	if otherTask.code != http.StatusCreated || otherCase.code != http.StatusCreated || caseTask.code != http.StatusCreated {
		t.Fatalf("member fixtures: %d %d %d", otherTask.code, otherCase.code, caseTask.code)
	}
	for name, id := range map[string]string{"another queue": otherTask.body["id"].(string), "another case": caseTask.body["id"].(string)} {
		if r := s.call(agent, "A", true, "POST", "/service-tasks/"+id+"/complete", ``, "If-Match", `"1"`); r.code != http.StatusNotFound {
			t.Errorf("%s: %d %v", name, r.code, r.body)
		}
		if got := s.ownerOne(`SELECT status FROM service_tasks WHERE id = $1`, id); got != "open" {
			t.Errorf("%s: status %s", name, got)
		}
	}
	// the database alone says the same (no application check in between)
	s.attend(agent, "A", func(ctx2 context.Context, q platformdb.Querier) {
		tag, err := q.Exec(ctx2, `UPDATE service_tasks SET status = 'done', completed_at = now(), completed_by_user_id = $2 WHERE id = $1`, otherTask.body["id"], agent)
		if err != nil || tag.RowsAffected() != 0 {
			t.Errorf("SQL completion of a task of another queue: rows=%d err=%v", tag.RowsAffected(), err)
		}
	})

	// another company: a task of B, through A's URL and through B's (no grant on B)
	memberB := s.user("tasks-member-b")
	s.directMember(memberB, "B")
	sessB := s.call(memberB, "B", false, "POST", "/service-sessions", fmt.Sprintf(`{"conversation_id":"%s"}`, s.conv["B"]))
	taskB := s.call(memberB, "B", false, "POST", "/service-tasks", fmt.Sprintf(`{"title":"Da B","session_id":"%s"}`, sessB.body["id"]))
	if taskB.code != http.StatusCreated {
		t.Fatalf("B fixture: %d %v", taskB.code, taskB.body)
	}
	bid := taskB.body["id"].(string)
	if r := s.call(agent, "A", true, "POST", "/service-tasks/"+bid+"/complete", ``, "If-Match", `"1"`); r.code != http.StatusNotFound {
		t.Errorf("B's task through A's URL: %d %v", r.code, r.body)
	}
	if r := s.call(agent, "B", true, "POST", "/service-tasks/"+bid+"/complete", ``, "If-Match", `"1"`); r.code < 400 {
		t.Errorf("B's task acting for B without a grant: %d %v", r.code, r.body)
	}
	if got := s.ownerOne(`SELECT status FROM service_tasks WHERE id = $1`, bid); got != "open" {
		t.Errorf("B's task: %s", got)
	}

	// the grant revoked: the next call concludes nothing
	s.exec(`UPDATE effective_access_grants SET status = 'revoked' WHERE user_id = $1`, agent)
	if r := s.call(agent, "A", true, "POST", "/service-tasks/"+tid+"/complete", ``, "If-Match", `"5"`); r.code < 400 {
		t.Fatalf("complete with a revoked grant: %d %v", r.code, r.body)
	}
	if got := s.ownerOne(`SELECT status FROM service_tasks WHERE id = $1`, tid); got != "open" {
		t.Fatalf("revoked grant: status %s", got)
	}
}
