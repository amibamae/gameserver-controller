package controllerruntime

import (
	"path/filepath"
	"slices"
	"testing"

	"github.com/amibamae/gameserver-controller/internal/protocolstate"
	"github.com/amibamae/gameserver-controller/internal/store"
)

// killedCall is how a wake recovers after its controller was killed while
// one call's reply was outstanding.
type killedCall string

const (
	// callRepeated: the call only reads, so the restart makes it again.
	callRepeated killedCall = "repeated"
	// callReconciled: an inspection proves the call took effect.
	callReconciled killedCall = "reconciled"
	// callHeld: nothing can prove the call's effect, so the wake waits for an
	// operator.
	callHeld killedCall = "held"
)

// wakeCalls are all calls of a wake, in order.
var wakeCalls = []struct {
	capability string
	after      killedCall
}{
	{"game.compatibility.check", callRepeated},
	{"storage.object.get", callRepeated},
	{"hosting.instance.create", callReconciled},
	{"hosting.instance.wait", callRepeated},
	{"hosting.bootstrap.deliver", callHeld},
	{"hosting.bootstrap.inspect", callRepeated},
	{"game.install", callHeld},
	{"game.restore", callHeld},
	{"game.restore.inspect", callRepeated},
	{"execution.unit.create", callHeld},
	{"execution.unit.start", callReconciled},
	{"execution.unit.inspect", callRepeated},
	{"game.readiness.check", callRepeated},
}

// ManagementReferenceWakeCall is one call of a wake. Writes is set for a
// call that changes something, which must never be repeated blindly.
type ManagementReferenceWakeCall struct {
	Capability string
	Writes     bool
}

// ManagementReferenceWakeCalls returns all calls of a wake, in order.
func ManagementReferenceWakeCalls() []ManagementReferenceWakeCall {
	calls := make([]ManagementReferenceWakeCall, len(wakeCalls))
	for i, call := range wakeCalls {
		calls[i] = ManagementReferenceWakeCall{Capability: call.capability, Writes: call.after != callRepeated}
	}
	return calls
}

// TestReferenceControllerRecoversAWakeKilledDuringAnyCall kills the
// controller process during each call of a wake, after the call took effect.
// The restarted controller finishes the wake on its one VM, or holds it for
// an operator without starting the game. It never repeats a writing call.
func TestReferenceControllerRecoversAWakeKilledDuringAnyCall(t *testing.T) {
	for index, call := range wakeCalls {
		t.Run(call.capability, func(t *testing.T) {
			t.Parallel()
			c := openColdReference(t)
			operationID := c.killDuringWake(t, call.capability)
			c.controller = c.start(t)
			if call.after == callHeld {
				c.requireHeldWake(t, operationID, index)
				return
			}
			woken := waitReferenceOperation(t, c.ctx, c.controller, operationID)
			requireWakeCalls(t, woken)
			attempts := 1
			if call.after == callRepeated {
				attempts = 2
			}
			if step := woken.Steps[index]; step.Attempt != attempts {
				t.Errorf("%s attempt = %d, want %d", step.StepID, step.Attempt, attempts)
			}
			c.requireWritesOnce(t, len(wakeCalls))
			c.requireRestoredReady(t, woken)
		})
	}
}

// killDuringWake hands the destroyed server to a helper controller process,
// which wakes it and is killed during the first call of capability.
func (c *coldReference) killDuringWake(t *testing.T, capability string) string {
	t.Helper()
	if err := c.controller.Close(); err != nil {
		t.Fatal(err)
	}
	if err := referenceWriteJSON(filepath.Join(c.f.dir, referenceCrashWake), c.backup.OperationID); err != nil {
		t.Fatal(err)
	}
	return killReferenceDuringCall(t, c.ctx, c.f, capability)
}

// requireHeldWake checks that the wake stopped at the call at index: the
// operation keeps the server lock, no later step ran, and no call was
// repeated.
func (c *coldReference) requireHeldWake(t *testing.T, operationID string, index int) {
	t.Helper()
	held := waitReferenceOperationState(t, c.ctx, c.controller, operationID, protocolstate.OperationNeedsOperator)
	requireWakeCalls(t, held)
	for position, step := range held.Steps {
		status, attempts := protocolstate.StepSucceeded, 1
		switch {
		case position == index:
			status = protocolstate.StepOutcomeUnknown
		case position > index:
			status, attempts = protocolstate.StepPending, 0
		}
		if step.Status != status || step.Attempt != attempts {
			t.Errorf("held %s = %s on attempt %d, want %s on attempt %d", step.StepID, step.Status, step.Attempt, status, attempts)
		}
	}
	c.requireWritesOnce(t, index+1)
	assertReferenceLock(t, c.controller.Store, operationID)
}

// requireWritesOnce checks that each writing call among the first reached
// calls of the wake was made once, and each later one never. No call outside
// the wake, such as a destroy, may have been made, except a lookup.
func (c *coldReference) requireWritesOnce(t *testing.T, reached int) {
	t.Helper()
	want := map[string]int{}
	for capability := range referenceCapabilityCounts(t, c.f.dir) {
		want[capability] = 0
	}
	// The lookup that proves an interrupted create only reads.
	delete(want, "hosting.instance.find_by_resource_key")
	for position, call := range wakeCalls {
		if call.after == callRepeated {
			delete(want, call.capability)
			continue
		}
		want[call.capability] = 0
		if position < reached {
			want[call.capability] = 1
		}
	}
	c.requireNewCalls(t, want)
}

// requireWakeCalls fails when a wake has a step that wakeCalls, and so the
// test above, does not cover.
func requireWakeCalls(t *testing.T, operation store.OperationRecord) {
	t.Helper()
	var got, want []string
	for _, step := range operation.Steps {
		got = append(got, step.CapabilityName)
	}
	for _, call := range wakeCalls {
		want = append(want, call.capability)
	}
	if !slices.Equal(got, want) {
		t.Fatalf("wake calls = %v, want %v", got, want)
	}
}
