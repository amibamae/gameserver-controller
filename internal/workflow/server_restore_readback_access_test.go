package workflow

import (
	"reflect"
	"strings"
	"testing"

	"github.com/amibamae/gameserver-controller/internal/adapter"
	"github.com/amibamae/gameserver-controller/internal/protocolstate"
	"github.com/amibamae/gameserver-controller/internal/store"
)

func TestStagedRestoreReferencesReachOnlyTheExactStorageRead(t *testing.T) {
	fixture := newRestorePlanTestFixture(t)
	setRestoreReadbackRefs(fixture, []adapter.SecretReference{{SecretRef: "systemd-credential://old-restore-reader", Purpose: "Read backup"}})
	operation, storage := prepareStagedRestore(t, fixture, brokerR3New(t, 128), stagedRestoreCase{})
	refs := testRestoreReadbackRefs()
	setRestoreReadbackRefs(fixture, refs)

	completed, err := stagedRestoreEngine(t, fixture).Run(t.Context(), operation.OperationID)
	if err != nil || completed.Record.Status != protocolstate.OperationSucceeded {
		t.Fatalf("restore status = %s, error = %v", completed.Record.Status, err)
	}
	calls := storage.Calls()
	if len(calls) != 1 || !reflect.DeepEqual(calls[0].Params.RequestContext.SecretRefs, refs) {
		t.Fatal("only the current trusted references should reach the exact storage read")
	}
	assertNoOtherRestoreInvocationRefs(t, fixture)
	record := string(mustMarshal(t, completed.Record))
	if strings.Contains(record, "systemd-credential://") {
		t.Fatal("restore persisted a dispatch-only storage reference")
	}
}

func TestStagedRestoreRefusesInvalidTrustedReferenceBeforeDispatch(t *testing.T) {
	fixture := newRestorePlanTestFixture(t)
	operation, storage := prepareStagedRestore(t, fixture, brokerR3New(t, 128), stagedRestoreCase{})
	setRestoreReadbackRefs(fixture, []adapter.SecretReference{{SecretRef: "synthetic-literal", Purpose: "Read backup"}})

	completed, err := stagedRestoreEngine(t, fixture).Run(t.Context(), operation.OperationID)
	if err != nil || completed.Record.Status != protocolstate.OperationFailed {
		t.Fatalf("restore with invalid trusted reference = %s, %v", completed.Record.Status, err)
	}
	if code := stepFieldString(completed.Record.Error, "code"); code != "core.workflow.secret_reference_failed" {
		t.Fatalf("invalid reference failure code = %q", code)
	}
	if len(storage.Calls()) != 0 || operationStep(completed.Record, restoreApplyStep).Status != protocolstate.StepPending {
		t.Fatal("invalid reference reached the storage adapter or restore write")
	}
}

func TestRestoreReadbackReferencesRejectUnboundAttempts(t *testing.T) {
	fixture := newRestorePlanTestFixture(t)
	operation, _ := prepareStagedRestore(t, fixture, brokerR3New(t, 128), stagedRestoreCase{})
	readback := runningRestoreReadForAccessTest(t, fixture, operation.OperationID)
	refs := testRestoreReadbackRefs()
	setRestoreReadbackRefs(fixture, refs)
	for _, test := range []struct {
		name   string
		change func(*store.OperationRecord, *store.OperationStep)
	}{
		{name: "different attempt", change: func(_ *store.OperationRecord, step *store.OperationStep) { step.Attempt++ }},
		{name: "different adapter", change: func(_ *store.OperationRecord, step *store.OperationStep) { step.AdapterID = "storage.other" }},
		{name: "cross-environment target", change: func(record *store.OperationRecord, _ *store.OperationStep) {
			record.Target.EnvironmentID = "production"
		}},
		{name: "request-supplied reference", change: func(record *store.OperationRecord, _ *store.OperationStep) {
			record.RequestSnapshot.SecretRefs = []store.SecretReference{{SecretRef: "systemd-credential://request-reader", Purpose: "Read backup"}}
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			record, step := readback.operation, readback.step
			test.change(&record, &step)
			if refs, err := fixture.workflow.SecretReferencesForStep(t.Context(), record, step); err == nil || len(refs) != 0 {
				t.Fatal("unbound readback received storage references")
			}
		})
	}
	assertReadbackReferenceCopy(t, fixture, readback, refs)
}

type runningRestoreRead struct {
	operation store.OperationRecord
	step      store.OperationStep
}

func runningRestoreReadForAccessTest(t *testing.T, fixture *restorePlanTestFixture, operationID string) runningRestoreRead {
	t.Helper()
	advanceToRestoreReadback(t, fixture, operationID, stagedRestoreCase{})
	current, err := fixture.operationStore.GetOperation(operationID)
	if err != nil {
		t.Fatal(err)
	}
	for i := range current.Record.Steps {
		if current.Record.Steps[i].StepID == restoreReadbackStepID(0) {
			current.Record.Steps[i].Status = protocolstate.StepRunning
			return runningRestoreRead{operation: current.Record, step: current.Record.Steps[i]}
		}
	}
	t.Fatal("expected a staged storage readback")
	return runningRestoreRead{}
}

func assertReadbackReferenceCopy(t *testing.T, fixture *restorePlanTestFixture, read runningRestoreRead, want []adapter.SecretReference) {
	t.Helper()
	refs, err := fixture.workflow.SecretReferencesForStep(t.Context(), read.operation, read.step)
	if err != nil || !reflect.DeepEqual(refs, want) {
		t.Fatalf("exact readback reference grant failed: %v", err)
	}
	refs[0].PermissionScope[0] = "storage.backup.delete"
	if want[0].PermissionScope[0] != "storage.backup.read" {
		t.Fatal("readback reference grant shares permission storage with the trusted profile")
	}
}

func assertNoOtherRestoreInvocationRefs(t *testing.T, fixture *restorePlanTestFixture) {
	t.Helper()
	for _, calls := range [][]adapter.InvokeRequest{fixture.hosting.Calls(), fixture.execution.Calls(), fixture.gameScript.Calls()} {
		for _, call := range calls {
			if len(call.Params.RequestContext.SecretRefs) != 0 {
				t.Fatalf("%s invocation received storage references", call.Params.Capability)
			}
		}
	}
}

func testRestoreReadbackRefs() []adapter.SecretReference {
	return []adapter.SecretReference{
		{SecretRef: "systemd-credential://restore-test-reader", Purpose: "Read backup", PermissionScope: []string{"storage.backup.read"}},
	}
}

func setRestoreReadbackRefs(fixture *restorePlanTestFixture, refs []adapter.SecretReference) {
	profile := fixture.profile
	profile.ReadbackSecretRefs = refs
	fixture.workflow.profiles = staticServerRestoreProfileResolver{profile}
}
