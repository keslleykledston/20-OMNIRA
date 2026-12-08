package adapters

import (
	"context"
	"testing"
	"time"
)

// Switching a person's sign-in account off and on when the platform operator deactivates or reactivates them (ADR-0038; audit
// AUTH-ONBOARDING priority 3).

func TestKeycloakAccountsDeactivationTurnsOffAnyAccountAndMarksIt(t *testing.T) {
	f, k := newFakeKeycloak(t)
	f.addUser("own", "pessoa@empresa.com", false, false, true) // the person's own account, in use, not created by OMNIRA

	changed, err := k.SetAccountEnabled(context.Background(), "PESSOA@empresa.com", false)
	if err != nil || !changed {
		t.Fatalf("SetAccountEnabled(false) = %v, %v", changed, err)
	}
	if f.users["own"]["enabled"] != false || f.attr("own", deactivatedAttribute) != "true" || f.users["own"]["firstName"] != "Keep" {
		t.Fatalf("the account is turned off, marked, and keeps everything else: %+v", f.users["own"])
	}
	if changed, err := k.SetAccountEnabled(context.Background(), "pessoa@empresa.com", false); err != nil || changed {
		t.Fatalf("a second deactivation changes nothing: %v, %v", changed, err)
	}
}

func TestKeycloakAccountsAnInvitationNeverTurnsBackOnADeactivatedAccount(t *testing.T) {
	f, k := newFakeKeycloak(t)
	f.addUser("pending", "convidada@empresa.com", true, true, true)
	f.bind("pending", "inv-1", time.Now().Add(time.Hour), true) // even one an earlier cancellation had turned off
	if _, err := k.SetAccountEnabled(context.Background(), "convidada@empresa.com", false); err != nil {
		t.Fatal(err)
	}
	if f.attr("pending", disabledAttribute) != "" {
		t.Fatal("the deactivation replaces the cancellation's mark: it is no longer an account OMNIRA may turn back on for an invitation")
	}
	puts := len(f.puts)
	if set, err := k.Prepare(context.Background(), loginFor("convidada@empresa.com", "inv-1", "N0va-Senha1")); err == nil || set {
		t.Fatalf("Prepare = %v, %v; an invitation must not turn a deactivated person back on", set, err)
	}
	if f.users["pending"]["enabled"] != false || len(f.puts) != puts {
		t.Fatal("the deactivated account was touched by an invitation")
	}
}

func TestKeycloakAccountsReactivationTurnsOnOnlyWhatTheDeactivationTurnedOff(t *testing.T) {
	f, k := newFakeKeycloak(t)
	f.addUser("p", "pessoa@empresa.com", false, false, true)
	f.addUser("blocked", "bloqueada@empresa.com", false, false, false) // turned off at Keycloak by an administrator
	ctx := context.Background()
	if _, err := k.SetAccountEnabled(ctx, "pessoa@empresa.com", false); err != nil {
		t.Fatal(err)
	}
	if changed, err := k.SetAccountEnabled(ctx, "pessoa@empresa.com", true); err != nil || !changed {
		t.Fatalf("reactivation: %v, %v", changed, err)
	}
	if f.users["p"]["enabled"] != true || f.attr("p", deactivatedAttribute) != "" {
		t.Fatalf("reactivated and unmarked: %+v", f.users["p"])
	}
	if changed, err := k.SetAccountEnabled(ctx, "bloqueada@empresa.com", true); err == nil || changed {
		t.Fatalf("an account an administrator turned off at Keycloak is not turned on by OMNIRA: %v, %v", changed, err)
	}
	if f.users["blocked"]["enabled"] != false {
		t.Fatal("the administrator's choice was overridden")
	}
	if changed, err := k.SetAccountEnabled(ctx, "ninguem@empresa.com", false); err != nil || changed {
		t.Fatalf("no account: nothing to do: %v, %v", changed, err)
	}
}
