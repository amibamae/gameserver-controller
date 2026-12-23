package controllerruntime

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/amibamae/gameserver-controller/internal/approval"
	"github.com/amibamae/gameserver-controller/internal/protocolstate"
	"github.com/amibamae/gameserver-controller/internal/store"
)

// interruptedReferenceController is a normally built reference controller
// with backup, restore and destroy enabled, whose configuration can be
// reopened over the same store after an interruption.
type interruptedReferenceController struct {
	f    referenceFixture
	text string
	ctx  context.Context
}

func openInterruptibleReferenceController(t *testing.T) (interruptedReferenceController, *Runtime) {
	t.Helper()
	requireReferenceLocalStreams(t)
	f := prepareReferenceFixture(t)
	c := newInterruptedReference(t, f, f.backupConfigText(t, privateReferenceStreamRoot(t))+referenceRestoreYAML+referenceAllowDestroyYAML)
	return c, c.start(t)
}

// newInterruptedReference holds the configuration text the controller is
// reopened with, and a deadline for the whole test.
func newInterruptedReference(t *testing.T, f referenceFixture, text string) interruptedReferenceController {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	t.Cleanup(cancel)
	return interruptedReferenceController{f: f, text: text, ctx: ctx}
}

func (c interruptedReferenceController) start(t *testing.T) *Runtime {
	t.Helper()
	controller := c.f.openConfig(t, c.text)
	cleanupReferenceController(t, controller)
	controller.StartRunner(c.ctx, func(message string, fields map[string]any) { t.Logf("runner: %s %v", message, fields) })
	return controller
}

// interrupt accepts request while the fixture withholds the reply of
// capability after applying it, closes the controller with the call
// outstanding, and returns the interrupted operation.
func (c interruptedReferenceController) interrupt(t *testing.T, controller *Runtime, capability string, request referenceRequest) store.OperationRecord {
	t.Helper()
	if err := referenceWriteJSON(filepath.Join(c.f.dir, referenceHoldReply), capability); err != nil {
		t.Fatal(err)
	}
	accepted, replayed, err := acceptKeyedReferenceOperation(t, c.ctx, controller, request)
	if err != nil || replayed {
		t.Fatalf("accept %s = replayed %v, %v", request.operation, replayed, err)
	}
	if _, err := pollReferenceMarker(c.ctx, filepath.Join(c.f.dir, referenceHeldApplied)); err != nil {
		t.Fatalf("wait for the held %s reply: %v", capability, err)
	}
	held := requireReferenceCapabilityStep(t, controller, accepted.Record.OperationID, capability, protocolstate.StepRunning)
	if held.Attempt != 1 || len(held.Output) != 0 {
		t.Fatalf("interrupted %s attempt %d output %s, want the first attempt without a reply", capability, held.Attempt, held.Output)
	}
	if err := controller.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(c.f.dir, referenceHoldReply)); err != nil {
		t.Fatal(err)
	}
	if err := referenceWriteJSON(filepath.Join(c.f.dir, referenceHeldReleased), "release"); err != nil {
		t.Fatal(err)
	}
	return accepted.Record
}

// recover reopens the controller, waits for the interrupted operation to
// succeed, and checks that capability was dispatched exactly once.
func (c interruptedReferenceController) recover(t *testing.T, interrupted store.OperationRecord, category, capability string) *Runtime {
	t.Helper()
	controller := c.start(t)
	completed := waitReferenceOperation(t, c.ctx, controller, interrupted.OperationID)
	step := requireReferenceCapabilityStep(t, controller, completed.OperationID, capability, protocolstate.StepSucceeded)
	if step.Attempt != 1 {
		t.Fatalf("recovered %s attempt = %d, want the original attempt", capability, step.Attempt)
	}
	if calls := referenceCallCapabilities(t, c.f.dir, category, capability); calls != 1 {
		t.Fatalf("%s called %d times across the restart, want 1", capability, calls)
	}
	return controller
}

func requireReferenceCapabilityStep(t *testing.T, controller *Runtime, operationID, capability string, status protocolstate.StepStatus) store.OperationStep {
	t.Helper()
	current, err := controller.Store.GetOperation(operationID)
	if err != nil {
		t.Fatal(err)
	}
	for _, step := range current.Record.Steps {
		if step.CapabilityName == capability && step.Status == status {
			return step
		}
	}
	t.Fatalf("operation %s has no %s step with status %s: %+v", operationID, capability, status, current.Record.Steps)
	return store.OperationStep{}
}

// prepareInterruptibleBackup provisions, stops and backs up the reference
// server and returns the backup and the stopped server.
func prepareInterruptibleBackup(t *testing.T, c interruptedReferenceController, controller *Runtime) (store.OperationRecord, store.LogicalServer) {
	t.Helper()
	provisionReferenceBackupServer(t, c.ctx, controller)
	runReferenceOperation(t, c.ctx, controller, "server.stop", referenceDocument{"drain": false})
	backup := runReferenceBackup(t, c.ctx, controller)
	return backup, requireReferenceServerState(t, controller, protocolstate.ServerStopped)
}

// prepareApprovedDestroy backs the reference server up, approves its exact
// destroy and returns the request.
func prepareApprovedDestroy(t *testing.T, c interruptedReferenceController, controller *Runtime) referenceDocument {
	t.Helper()
	backup, stopped := prepareInterruptibleBackup(t, c, controller)
	manager, err := approval.NewManager(controller.Store)
	if err != nil {
		t.Fatal(err)
	}
	exact := grantReferenceApproval(t, manager, approval.Plan{Action: "server.destroy", ServerID: referenceServer,
		EnvironmentID: referenceEnvironment, InstanceRef: stopped.InstanceRef, BackupID: backup.OperationID,
		BackupProfile: referenceStorage, DataGenerationID: stopped.DataGenerationID})
	return referenceDestroyRequest(backup.OperationID, exact)
}

// TestReferenceControllerRecoversAnInterruptedDestroy loses the provider's
// destroy reply after the VM is gone. The restarted controller inspects the
// exact instance, confirms it destroyed, and completes the operation
// without a second destroy call.
func TestReferenceControllerRecoversAnInterruptedDestroy(t *testing.T) {
	c, controller := openInterruptibleReferenceController(t)
	interrupted := c.interrupt(t, controller, "hosting.instance.destroy",
		referenceRequest{"server.destroy", "server.destroy", prepareApprovedDestroy(t, c, controller)})

	recovered := c.recover(t, interrupted, "hosting", "hosting.instance.destroy")
	requireReferenceServerState(t, recovered, protocolstate.ServerDestroyed)
}

// TestReferenceControllerLeavesALostRestoreReplyToAnOperator loses the
// game's whole restore reply after the bytes are written, so the controller
// never learns the restore execution reference. The restarted controller
// cannot ask game.restore.inspect about an execution it cannot name, so it
// suspends for an operator. It never restores again, and the server's data
// generation stays unknown.
func TestReferenceControllerLeavesALostRestoreReplyToAnOperator(t *testing.T) {
	c, controller := openInterruptibleReferenceController(t)
	backup, stopped := prepareInterruptibleBackup(t, c, controller)
	manager, err := approval.NewManager(controller.Store)
	if err != nil {
		t.Fatal(err)
	}
	exact := grantReferenceApproval(t, manager, approval.Plan{Action: "server.restore", ServerID: referenceServer,
		EnvironmentID: referenceEnvironment, InstanceRef: stopped.InstanceRef, BackupID: backup.OperationID, DataGenerationID: stopped.DataGenerationID})
	interrupted := c.interrupt(t, controller, "game.restore",
		referenceRequest{"server.restore", "server.restore", referenceRestoreRequest(backup.OperationID, exact)})

	restarted := c.start(t)
	suspended := waitReferenceOperationState(t, c.ctx, restarted, interrupted.OperationID, protocolstate.OperationNeedsOperator)
	if code := referenceErrorCode(t, suspended); code != "core.reconciliation.operator_required" {
		t.Fatalf("lost restore reply suspended with %q, want core.reconciliation.operator_required", code)
	}
	if step := requireReferenceCapabilityStep(t, restarted, interrupted.OperationID, "game.restore", protocolstate.StepOutcomeUnknown); step.Attempt != 1 {
		t.Fatalf("lost restore attempt = %d, want the original attempt", step.Attempt)
	}
	for capability, want := range map[string]int{"game.restore": 1, "game.restore.inspect": 0} {
		if calls := referenceCallCapabilities(t, c.f.dir, "game", capability); calls != want {
			t.Fatalf("%s called %d times across the restart, want %d", capability, calls, want)
		}
	}
	server := requireReferenceServerState(t, restarted, protocolstate.ServerRestoring)
	if server.DataGenerationStatus != "unknown" || server.DataGenerationID != "" {
		t.Fatalf("server after a lost restore reply has generation %q (%s), want unknown", server.DataGenerationID, server.DataGenerationStatus)
	}
}

func referenceErrorCode(t *testing.T, operation store.OperationRecord) string {
	t.Helper()
	var problem struct {
		Code string `json:"code"`
	}
	if err := json.Unmarshal(operation.Error, &problem); err != nil {
		t.Fatalf("decode operation error %s: %v", operation.Error, err)
	}
	return problem.Code
}
