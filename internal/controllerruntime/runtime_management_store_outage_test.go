package controllerruntime_test

import (
	"maps"
	"testing"

	runtime "github.com/amibamae/gameserver-controller/internal/controllerruntime"
	"github.com/amibamae/gameserver-controller/internal/protocolstate"
	"github.com/amibamae/gameserver-controller/internal/store"
)

// lostCreateLookup finds the VM of a create whose reply was lost.
const lostCreateLookup = "hosting.instance.find_by_resource_key"

// storeOutageCase is one mutating wake call whose result the store could not
// record, and how the wake must end once the store can write again.
type storeOutageCase struct {
	name       string
	capability string
	// notYet are calls that must not happen before the lost result is settled.
	notYet []string
	// after are the exact calls the wake makes once the store can write.
	after map[string]int
	// ends is the status the wake must settle at.
	ends protocolstate.OperationStatus
	// held is the error code of a wake that must wait for an operator.
	held string
}

// TestManagementWakeSurvivesAStoreThatCannotWrite wakes a server from its
// backup and stops the operation store from writing just as a provider call
// takes effect. The running controller must call nothing more while it cannot
// record results, and settle the same operation once it can, without a
// restart and without repeating the call.
func TestManagementWakeSurvivesAStoreThatCannotWrite(t *testing.T) {
	for _, tc := range []storeOutageCase{
		{name: "create", capability: "hosting.instance.create", ends: protocolstate.OperationSucceeded,
			notYet: []string{lostCreateLookup, "hosting.instance.wait", "game.restore", "execution.unit.start"},
			after:  map[string]int{lostCreateLookup: 1, "game.restore": 1, "execution.unit.start": 1}},
		{name: "restore", capability: "game.restore", ends: protocolstate.OperationNeedsOperator, held: "core.reconciliation.operator_required",
			notYet: []string{"game.restore.inspect", "execution.unit.start"},
			after:  map[string]int{lostCreateLookup: 0, "execution.unit.start": 0}},
		// One inspection settles the lost start; the other is the wake's own
		// next step.
		{name: "unit start", capability: "execution.unit.start", ends: protocolstate.OperationSucceeded,
			notYet: []string{"execution.unit.inspect"},
			after:  map[string]int{lostCreateLookup: 0, "execution.unit.inspect": 2}},
	} {
		t.Run(tc.name, func(t *testing.T) { runStoreOutageWake(t, tc) })
	}
}

func runStoreOutageWake(t *testing.T, tc storeOutageCase) {
	fixture := runtime.NewManagementReferenceFixture(t)
	controller, outage := fixture.OpenWakeableWithStoreOutage(t)
	h := serveReferenceHTTP(t, controller)
	h.issueKey(t, wakeReferencePermissions)
	backupID := destroyReferenceServerAfterBackup(t, h)
	before := fixture.CapabilityCounts(t)

	outage.StartAfter(tc.capability)
	wake := referenceSubmission{"server.provision", "wake-store-outage", runtime.ManagementReferenceWakeRequest(t, backupID)}
	wakeID := acceptedProvisionID(t, h.send(t, wake))
	outage.WaitRefused(t, h.ctx, 1)
	first := fixture.CapabilityCounts(t)
	// The second refusal is the runner's next scan taking the wake up again.
	outage.WaitRefused(t, h.ctx, 2)
	// The third comes only after that run has ended, or after any call it made
	// although it could not record the lost result.
	requireSameWake(t, h, wake, wakeID)
	outage.WaitRefused(t, h.ctx, 3)
	during := fixture.CapabilityCounts(t)
	if !maps.Equal(during, first) {
		t.Fatalf("adapter calls while the store could not write: %v -> %v, want none", first, during)
	}
	for _, capability := range tc.notYet {
		if during[capability] != before[capability] {
			t.Errorf("%s was called before the lost %s was settled", capability, tc.capability)
		}
	}
	requireUnrecordedCall(t, h, wakeID, tc.capability)

	outage.End()
	requireSameWake(t, h, wake, wakeID)
	record := runtime.WaitManagementReferenceOperationState(t, h.ctx, controller, wakeID, tc.ends)
	calls := fixture.CapabilityCounts(t)
	if made := calls[tc.capability] - before[tc.capability]; made != 1 {
		t.Errorf("%s was called %d times, want once", tc.capability, made)
	}
	for capability, want := range tc.after {
		if made := calls[capability] - during[capability]; made != want {
			t.Errorf("%s was called %d times after the outage, want %d", capability, made, want)
		}
	}
	if tc.ends == protocolstate.OperationNeedsOperator {
		requireHeldWake(t, h, record, tc.held)
		return
	}
	if server := readReferenceServer(t, h); server.State != protocolstate.ServerReady || server.LastOperation != wakeID {
		t.Fatalf("server after the store outage = %+v, want ready by %s", server, wakeID)
	}
	fixture.AssertRestoredWorld(t)
}

// requireSameWake resends the wake, which must return the original operation.
func requireSameWake(t *testing.T, h *referenceHTTP, wake referenceSubmission, id string) {
	t.Helper()
	if resent := acceptedProvisionID(t, h.send(t, wake)); resent != id {
		t.Fatalf("resent wake = %q, want the original operation %q", resent, id)
	}
}

// requireUnrecordedCall checks that the durable record still shows the call
// as claimed once and unanswered, so nothing took its result for granted.
func requireUnrecordedCall(t *testing.T, h *referenceHTTP, id, capability string) {
	t.Helper()
	stored, err := h.controller.Store.GetOperation(id)
	if err != nil {
		t.Fatal(err)
	}
	for _, step := range stored.Record.Steps {
		if step.CapabilityName != capability {
			continue
		}
		if stored.Record.Status != protocolstate.OperationRunning || step.Status != protocolstate.StepRunning || step.Attempt != 1 {
			t.Fatalf("during the outage the wake is %s with %s %s attempt %d, want running, running attempt 1",
				stored.Record.Status, capability, step.Status, step.Attempt)
		}
		return
	}
	t.Fatalf("the wake has no %s step", capability)
}

// requireHeldWake checks that the wake waits for an operator with
// code and that the server never became ready.
func requireHeldWake(t *testing.T, h *referenceHTTP, record store.OperationRecord, want string) {
	t.Helper()
	if code := referenceProtocolErrorCode(t, record.Error); code != want {
		t.Errorf("wake is held with %s, want %s", code, want)
	}
	if server := readReferenceServer(t, h); server.State == protocolstate.ServerReady {
		t.Errorf("server became ready although its restore was not proved")
	}
}
