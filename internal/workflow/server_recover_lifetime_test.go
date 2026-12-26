package workflow

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/amibamae/gameserver-controller/internal/protocolstate"
	"github.com/amibamae/gameserver-controller/internal/store"
)

const recoverLifetimeRefusal = "too little of the readiness assertion's lifetime is left to restart and register the server again"

// TestServerRecoverRefusesToDrainNearAssertionExpiry resumes a recovery that
// was planned too long ago to register the backend again. It stops before the
// drain, and spends no recovery attempt.
func TestServerRecoverRefusesToDrainNearAssertionExpiry(t *testing.T) {
	f := newRecoverFixture(t)
	f.workflow.now = func() time.Time { return time.Now().Add(-recoverTestTTL) }
	accepted := f.accept(t)
	f.workflow.now = time.Now
	settled, err := f.engine(t, f.store, f.workflow).Run(context.Background(), accepted.Record.OperationID)
	if err != nil || settled.Record.Status != protocolstate.OperationFailed {
		t.Fatalf("run = %s, %v; want failed", settled.Record.Status, err)
	}
	if code, _ := operationError(t, settled.Record.Error); code != "core.workflow.dispatch_guard_failed" {
		t.Fatalf("failure code = %s", code)
	}
	for _, capability := range []string{"integration.proxy.backend.drain", "game.save.request", "execution.unit.restart"} {
		if got := f.log.count(capability); got != 0 {
			t.Fatalf("%s calls = %d, want none", capability, got)
		}
	}
	attempts, err := f.store.RecoveryAttempts(startTestEnvID, startTestServerID)
	if err != nil || len(attempts) != 0 {
		t.Fatalf("recovery attempts = %#v, %v; want none", attempts, err)
	}
}

func TestRecoverLifetimeBoundary(t *testing.T) {
	now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	profile := ServerRecoverProfile{GracePeriodSeconds: 60}
	expiring := func(left time.Duration) string {
		return `{"readiness_assertion":{"expires_at":"` + now.Add(left).Format(time.RFC3339Nano) + `"}}`
	}
	for _, test := range []struct{ name, input, want string }{
		{"exactly enough", expiring(3 * time.Minute), ""},
		{"just too little", expiring(3*time.Minute - time.Nanosecond), recoverLifetimeRefusal},
		{"already expired", expiring(-time.Second), recoverLifetimeRefusal},
		{"no input", "", "recorded registration has no readable readiness assertion"},
		{"no expiry", `{"readiness_assertion":{}}`, "recorded readiness assertion has an invalid expiry"},
	} {
		t.Run(test.name, func(t *testing.T) {
			operation := store.OperationRecord{Steps: []store.OperationStep{{StepID: recoverRegisterStep, Input: json.RawMessage(test.input)}}}
			got := ""
			if err := checkRecoverLifetime(operation, profile, now); err != nil {
				got = err.Error()
			}
			if got != test.want {
				t.Fatalf("lifetime check = %q, want %q", got, test.want)
			}
		})
	}
}
