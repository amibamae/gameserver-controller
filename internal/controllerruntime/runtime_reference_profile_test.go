package controllerruntime

import (
	"context"
	"errors"
	"testing"
	"time"
)

// TestReferenceControllerDoesNotOfferStandaloneRestart pins the Protocol
// 1.0.0 reference profile (docs/PROTOCOL_1_0_PROFILE.md): even with every
// reference operation opted in, the controller offers no operation that
// dispatches execution.unit.restart. A valid server.recover request is
// refused before anything is recorded or any adapter is called.
func TestReferenceControllerDoesNotOfferStandaloneRestart(t *testing.T) {
	fixture := prepareReferenceFixture(t)
	controller := fixture.open(t, false)
	cleanupReferenceController(t, controller)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	if controller.SupportsOperation("server.recover") || controller.SupportsServerOperation("server.recover", referenceServer, referenceEnvironment) {
		t.Fatal("reference controller advertises server.recover")
	}
	accepted, replayed, err := acceptReferenceOperation(t, ctx, controller, "server.recover",
		referenceDocument{"expected_instance_ref": referenceInstance()})
	if !errors.Is(err, ErrUnsupportedOperation) {
		t.Fatalf("server.recover returned %v, want ErrUnsupportedOperation", err)
	}
	if replayed || accepted.Record.OperationID != "" {
		t.Fatalf("refused server.recover recorded operation %q (replayed %v)", accepted.Record.OperationID, replayed)
	}
	for _, role := range []string{"hosting", "execution", "game"} {
		if calls := referenceCalls(t, fixture.dir, role); len(calls) != 0 {
			t.Fatalf("refused server.recover reached the %s adapter: %v", role, calls)
		}
	}
}
