package adapters_test

import (
	"net/http"
	"testing"
	"time"
)

// CP.09 R9. A Hub agent classifies a contact with a company of the instance's ERP directory. The directory is asked with no transaction open; the
// grant is revoked while the ERP answers; the database half runs in a new short session that re-enters the delegated context (lock_served_tenant) and
// is refused: no account, no link, no kind change.
func TestDelegatedClassificationRevokedWhileTheERPAnswersWritesNothing(t *testing.T) {
	w := newWorld(t)
	erp := newFakeERP(t)
	entered, release := make(chan struct{}, 4), make(chan struct{})
	erp.hold = func() {
		entered <- struct{}{}
		<-release
	}
	api := w.erpAPI(t)
	agent := w.ticketAgent(t, "classifier-r9", "A", "conversation.read", "contact.read", "contact.classify", "account.read")
	w.erpFor(t, "A", erp)
	hub := "hub:" + w.hub.String()
	contact := w.contactOf("A")
	url := "/api/v1/tenants/" + w.tenant["A"].String() + "/contacts/" + contact.String() + "/classification"

	type answer struct {
		code int
		body string
	}
	done := make(chan answer, 1)
	go func() {
		code, body := api.do("PUT", url, `{"kind":"customer","accounts":[{"directory_company_id":"co-1","primary":true}]}`, agent, hub)
		done <- answer{code, body}
	}()
	select {
	case <-entered:
	case <-time.After(10 * time.Second):
		close(release)
		t.Fatal("the handler never reached the ERP")
	}
	w.exec(`UPDATE effective_access_grants SET status = 'revoked' WHERE user_id = $1 AND tenant_id = $2`, agent, w.tenant["A"])
	close(release)
	var a answer
	select {
	case a = <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("the request never finished")
	}
	if a.code != http.StatusForbidden && a.code != http.StatusNotFound {
		t.Fatalf("after the revocation: %d %s, want 403/404", a.code, a.body)
	}
	if got := w.ownerOne(`SELECT kind FROM contacts WHERE id = $1`, contact); got != "unclassified" {
		t.Errorf("a revoked agent changed the kind: %s", got)
	}
	if n := w.count(`SELECT count(*) FROM customer_accounts WHERE tenant_id = $1`, w.tenant["A"]); n != 0 {
		t.Errorf("a revoked agent created %d accounts", n)
	}
}
