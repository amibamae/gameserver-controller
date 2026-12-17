package workflow

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/amibamae/gameserver-controller/internal/protocolstate"
	"github.com/amibamae/gameserver-controller/internal/store"
)

// provisionReadSteps are the read-only provision steps.
var provisionReadSteps = []string{provisionCompatibilityStep, provisionWaitStep, provisionBootstrapInspect,
	provisionRestoreInspectStep, provisionInspectUnitStep, provisionReadinessStep}

// provisionWritingSteps are the provision steps that change something.
var provisionWritingSteps = []string{provisionCreateStep, provisionBootstrapStep, provisionInstallStep,
	provisionRestoreStep, provisionCreateUnitStep, provisionStartUnitStep}

// provisionWithCreate is a provision record whose create step has status.
func provisionWithCreate(status protocolstate.StepStatus) store.OperationRecord {
	return store.OperationRecord{OperationType: "server.provision",
		Steps: []store.OperationStep{{StepID: provisionCreateStep, Status: status}}}
}

// TestProvisionKeepsOnlyReadsAfterTheCreate pins which interrupted calls a
// provision keeps for the next run: its read-only steps, and only once the
// create has succeeded and a VM exists.
func TestProvisionKeepsOnlyReadsAfterTheCreate(t *testing.T) {
	w := &ServerProvisionWorkflow{}
	created := provisionWithCreate(protocolstate.StepSucceeded)
	for _, id := range provisionReadSteps {
		if !w.RetryInterruptedRead(created, store.OperationStep{StepID: id}) {
			t.Errorf("%s after the create is not kept, want kept", id)
		}
	}
	for _, id := range append(provisionWritingSteps, "readback-0", "unknown-step") {
		if w.RetryInterruptedRead(created, store.OperationStep{StepID: id}) {
			t.Errorf("%s is kept, want only read-only steps kept", id)
		}
	}
	for _, status := range []protocolstate.StepStatus{protocolstate.StepPending, protocolstate.StepRunning, protocolstate.StepOutcomeUnknown, protocolstate.StepFailed} {
		if w.RetryInterruptedRead(provisionWithCreate(status), store.OperationStep{StepID: provisionWaitStep}) {
			t.Errorf("wait with a %s create is kept, want kept only after a succeeded create", status)
		}
	}
	other := provisionWithCreate(protocolstate.StepSucceeded)
	other.OperationType = "server.start"
	if w.RetryInterruptedRead(other, store.OperationStep{StepID: provisionWaitStep}) {
		t.Error("a server.start step is kept by the provision workflow")
	}
	if w.RetryInterruptedRead(store.OperationRecord{OperationType: "server.provision"}, store.OperationStep{StepID: provisionWaitStep}) {
		t.Error("a provision without a create step is kept")
	}
}

// TestProvisionRepeatsAnUnfinishedRead reconciles each read-only step left
// running by a stop or crash as safe to repeat, keeping its reference.
func TestProvisionRepeatsAnUnfinishedRead(t *testing.T) {
	ref := json.RawMessage(`{"kind":"instance"}`)
	for _, id := range provisionReadSteps {
		resolution, err := (&ServerProvisionWorkflow{}).Reconcile(context.Background(), provisionWithCreate(protocolstate.StepSucceeded),
			store.OperationStep{StepID: id, ExternalOperationRef: ref})
		if err != nil || resolution.State != ResolutionSafeToRetry || string(resolution.ExternalOperationRef) != string(ref) {
			t.Errorf("reconcile %s = %+v, %v; want safe to retry with its reference", id, resolution, err)
		}
	}
	resolution, err := (&ServerProvisionWorkflow{}).Reconcile(context.Background(), provisionWithCreate(protocolstate.StepSucceeded),
		store.OperationStep{StepID: provisionInstallStep, ExternalOperationRef: ref})
	if err != nil || resolution.State != ResolutionNeedsOperator {
		t.Errorf("reconcile %s = %+v, %v; want needs operator", provisionInstallStep, resolution, err)
	}
}
