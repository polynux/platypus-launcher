package main

import (
	"context"
	"strings"
	"testing"
	"time"

	"platypus/internal/steamcm/steamcmtest"
)

// A logon that eats the time budget must not send the code: core has given
// up by then, and the user would redeem it without being told.
func TestRedeemSlowLogonNeverSendsTheCode(t *testing.T) {
	f := useSocialFake(t, steamcmtest.Config{LogonDelay: 300 * time.Millisecond})
	old := redeemBudget
	redeemBudget = redeemMinCall + 100*time.Millisecond
	t.Cleanup(func() { redeemBudget = old })
	err := runRedeem(context.Background(), request{RefreshToken: testToken(testSelfID), Key: "FAKE-CODE"})
	if err == nil || !strings.Contains(err.Error(), "wasn't sent") {
		t.Fatalf("err = %v, want the code-wasn't-sent error", err)
	}
	for _, ev := range f.Events() {
		if strings.Contains(ev, registerCDKey) {
			t.Fatalf("the code was sent anyway: %v", f.Events())
		}
	}
}
