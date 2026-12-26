package controllerruntime

import (
	"reflect"
	"strings"
	"testing"

	"github.com/amibamae/gameserver-controller/internal/protocolstate"
)

// TestReferenceControllerStopsAServerRecoveryLeftDegraded brings back a server
// that a rejected drain left degraded and whose game then healed by itself.
// Recovery refuses it because the game is healthy, so the way back is a saved
// stop and a start.
func TestReferenceControllerStopsAServerRecoveryLeftDegraded(t *testing.T) {
	f := newRecoverFixture(t)
	f.bridge.state = "unregistered"
	controller := f.startReady(t)
	f.setHealth(t, "fail")
	accepted, _, err := acceptKeyedReferenceOperation(t, f.ctx, controller, recoverRequest("recover-1"))
	if err != nil {
		t.Fatal(err)
	}
	waitReferenceOperationState(t, f.ctx, controller, accepted.Record.OperationID, protocolstate.OperationFailed)
	requireReferenceServerState(t, controller, protocolstate.ServerDegraded)
	f.setHealth(t, "pass")

	before := referenceCallCounts(t, f.f.dir)
	const drain = "configured proxy drain requires a trusted proxy profile and adapter integration"
	_, _, err = acceptKeyedReferenceOperation(t, f.ctx, controller, referenceRequest{"server.stop", "stop-1", referenceDocument{}})
	if err == nil || !strings.Contains(err.Error(), drain) {
		t.Fatalf("stop with the default drain = %v, want %q", err, drain)
	}
	if after := referenceCallCounts(t, f.f.dir); !reflect.DeepEqual(after, before) {
		t.Fatalf("a refused stop reached adapters: %v -> %v", before, after)
	}

	runKeyedReferenceOperation(t, f.ctx, controller, referenceRequest{"server.stop", "stop-2", referenceDocument{"drain": false}})
	requireReferenceServerState(t, controller, protocolstate.ServerStopped)
	f.requireUnit(t, "stopped", 1)
	if saves := referenceCallCapabilities(t, f.f.dir, "game", "game.save.request"); saves != 1 {
		t.Fatalf("game saved %d times, want 1", saves)
	}

	runKeyedReferenceOperation(t, f.ctx, controller, referenceRequest{"server.start", "start-2", referenceDocument{}})
	requireReferenceServerState(t, controller, protocolstate.ServerReady)
	f.requireUnit(t, "running", 2)
}
