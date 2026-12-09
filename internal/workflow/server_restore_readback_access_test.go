package workflow

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/amibamae/gameserver-controller/internal/adapter"
	"github.com/amibamae/gameserver-controller/internal/fakeadapter"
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
	for _, tc := range []struct {
		name  string
		ref   string
		scope []string
	}{
		{name: "literal", ref: "synthetic-literal", scope: []string{"storage.backup.read"}},
		{name: "unscoped", ref: "systemd-credential://restore-test-unscoped"},
		{name: "empty URI body", ref: "systemd-credential://", scope: []string{"storage.backup.read"}},
		{name: "write access", ref: "systemd-credential://restore-test-writer", scope: []string{"storage.backup.write"}},
		{name: "mixed access", ref: "systemd-credential://restore-test-mixed", scope: []string{"storage.backup.read", "storage.backup.delete"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assertRestoreReferenceDispatchRefused(t, adapter.SecretReference{SecretRef: tc.ref, Purpose: "Read backup", PermissionScope: tc.scope})
		})
	}
}

func assertRestoreReferenceDispatchRefused(t *testing.T, ref adapter.SecretReference) {
	t.Helper()
	fixture := newRestorePlanTestFixture(t)
	operation, storage := prepareStagedRestore(t, fixture, brokerR3New(t, 128), stagedRestoreCase{})
	setRestoreReadbackRefs(fixture, []adapter.SecretReference{ref})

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

func TestStagedRestorePlanningRejectsRequestSecretReferences(t *testing.T) {
	fixture := newRestorePlanTestFixture(t)
	configured, err := fixture.workflow.WithStagedReadbacks(brokerR3New(t, 128))
	if err != nil {
		t.Fatal(err)
	}
	operation := fixture.newOperation("restore-injected-refs", restoreR3Replace)
	operation.RequestSnapshot.SecretRefs = []store.SecretReference{{SecretRef: "systemd-credential://request-reader", Purpose: "Read backup"}}
	steps, err := configured.BuildPlan(t.Context(), operation)
	if err != errRestoreReadbackRequestRefs || len(steps) != 0 {
		t.Fatal("restore planning accepted request-supplied storage references")
	}
}

func TestRestoreReadbackReferencesRejectUnboundAttempts(t *testing.T) {
	fixture := newRestorePlanTestFixture(t)
	operation, storage := prepareStagedRestore(t, fixture, brokerR3New(t, 128), stagedRestoreCase{})
	readback := captureRestoreReadClaim(t, fixture, storage, operation.OperationID)
	refs := testRestoreReadbackRefs()
	setRestoreReadbackRefs(fixture, refs)
	for _, test := range []struct {
		name   string
		change func(*store.OperationRecord, *store.OperationStep)
	}{
		{name: "wrong current step", change: func(record *store.OperationRecord, _ *store.OperationStep) {
			record.CurrentStepID = stringPointer(restoreApplyStep)
		}},
		{name: "operation not running", change: func(record *store.OperationRecord, _ *store.OperationStep) {
			record.Status = protocolstate.OperationWaiting
		}},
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

func TestStagedRestoreDoesNotPersistUnexpectedExternalReference(t *testing.T) {
	fixture := newRestorePlanTestFixture(t)
	operation, storage := prepareStagedRestore(t, fixture, brokerR3New(t, 128), stagedRestoreCase{})
	setRestoreReadbackRefs(fixture, testRestoreReadbackRefs())
	step := operationStep(operation, restoreReadbackStepID(0))
	now := time.Now().UTC()
	output := mustMarshal(t, map[string]any{
		"object_ref": stepField(step.Input, "object_ref"), "bytes_sent": len(storage.data),
		"computed_checksum": stepField(step.Input, "expected_checksum"), "observed_at": now, "transfer_state": "complete",
	})
	external := json.RawMessage(`{"adapter_id":"storage.fake","environment_id":"staging","resource_kind":"readback","external_id":"systemd-credential://restore-test-reader"}`)
	if err := storage.SetScript("storage.object.get", fakeadapter.Reply{
		Outcome: adapter.OutcomeCompleted, Output: output, ObservedAt: now, ExternalOperationRef: external,
	}); err != nil {
		t.Fatal(err)
	}
	completed, err := stagedRestoreEngine(t, fixture).Run(t.Context(), operation.OperationID)
	if err != nil || completed.Record.Status != protocolstate.OperationFailed ||
		stepFieldString(completed.Record.Error, "code") != "core.workflow.step_postcondition_failed" {
		t.Fatalf("unexpected readback reference result = %s, %v", completed.Record.Status, err)
	}
	if strings.Contains(string(mustMarshal(t, completed.Record)), "systemd-credential://") {
		t.Fatal("an unexpected adapter reference leaked into the durable operation")
	}
}

type runningRestoreRead struct {
	operation store.OperationRecord
	step      store.OperationStep
}

func captureRestoreReadClaim(t *testing.T, fixture *restorePlanTestFixture, storage *stagedRestoreStorage, operationID string) runningRestoreRead {
	t.Helper()
	var read runningRestoreRead
	storage.beforeReply = func(context.Context) error {
		current, err := fixture.operationStore.GetOperation(operationID)
		if err == nil {
			read.operation = current.Record
			read.step = operationStep(current.Record, restoreReadbackStepID(0))
		}
		return err
	}
	completed, err := stagedRestoreEngine(t, fixture).Run(t.Context(), operationID)
	if err != nil || completed.Record.Status != protocolstate.OperationSucceeded || !restoreReadbackClaimMatches(read.operation, read.step) {
		t.Fatalf("failed to capture actual durable read claim: status=%s error=%v", completed.Record.Status, err)
	}
	return read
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
