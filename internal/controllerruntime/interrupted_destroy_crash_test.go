package controllerruntime

import (
	"path/filepath"
	"testing"

	"github.com/amibamae/gameserver-controller/internal/protocolstate"
	"github.com/amibamae/gameserver-controller/internal/store"
)

// TestReferenceControllerRecoversADestroyKilledAfterTheVMIsGone kills the
// controller process after the provider destroyed the VM and before its reply
// arrived. A closed controller records that the reply was lost; a killed one
// leaves the call recorded as running. The restarted controller must prove the
// destroy by inspecting the exact instance, and must never send it again.
func TestReferenceControllerRecoversADestroyKilledAfterTheVMIsGone(t *testing.T) {
	const destroy, inspect = "hosting.instance.destroy", "hosting.instance.inspect"
	c, controller := openInterruptibleReferenceController(t)
	request := prepareApprovedDestroy(t, c, controller)
	if err := controller.Close(); err != nil {
		t.Fatal(err)
	}
	if err := referenceWriteJSON(filepath.Join(c.f.dir, referenceCrashDestroy), request); err != nil {
		t.Fatal(err)
	}
	killed := requireKilledDuring(t, c.f, killReferenceDuringCall(t, c.ctx, c.f, destroy), destroy)
	inspected := referenceCallCapabilities(t, c.f.dir, "hosting", inspect)

	recovered := c.recover(t, killed, "hosting", destroy)
	requireReferenceServerState(t, recovered, protocolstate.ServerDestroyed)
	// One inspection settles the lost destroy; the other is the destroy's own
	// last step.
	if made := referenceCallCapabilities(t, c.f.dir, "hosting", inspect) - inspected; made != 2 {
		t.Fatalf("%s called %d times after the kill, want 2", inspect, made)
	}
}

// requireKilledDuring reads the store a killed controller left behind and
// checks that the call to capability is still recorded as running, on its
// first attempt and without a result.
func requireKilledDuring(t *testing.T, f referenceFixture, operationID, capability string) store.OperationRecord {
	t.Helper()
	durable, err := store.OpenBolt(filepath.Join(f.dir, "state", "controller.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := durable.Close(); err != nil {
			t.Error(err)
		}
	}()
	current, err := durable.GetOperation(operationID)
	if err != nil {
		t.Fatal(err)
	}
	for _, step := range current.Record.Steps {
		if step.CapabilityName == capability && step.Status == protocolstate.StepRunning && step.Attempt == 1 && len(step.Output) == 0 {
			return current.Record
		}
	}
	t.Fatalf("killed operation %s has no running first %s call: %+v", operationID, capability, current.Record.Steps)
	return store.OperationRecord{}
}
